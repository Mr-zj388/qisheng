// Package sqlite 打开并迁移插件自己的 SQLite 数据库。
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	_ "modernc.org/sqlite"
)

const maxReadConnections = 4

// DB 供插件用 Read 查询，用 Write 执行写入和读写事务。
type DB struct {
	Read  *sql.DB
	Write *sql.DB
}

// Open 在 Start 中调用。插件须在清单中声明对 storage.v1.StorageService 的依赖，
// 并传入通过 //go:embed migrations 得到的文件系统。数据库就绪后由 host.Defer 接管关闭。
func Open(ctx context.Context, host sdk.Host, migrations fs.FS) (_ *DB, err error) {
	conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return nil, fmt.Errorf("取得存储服务: %w", err)
	}
	paths, err := storagev1.NewStorageServiceClient(conn).GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return nil, fmt.Errorf("取得插件存储路径: %w", err)
	}

	// 以文件 URI 传递绝对路径，保留 Windows 盘符并转义路径中的 # 和 %。
	path := filepath.ToSlash(paths.GetDatabasePath())
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	params := url.Values{"_pragma": {"busy_timeout(5000)", "foreign_keys(ON)"}}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: params.Encode()}
	write, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 写连接: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, write.Close())
		}
	}()
	write.SetMaxOpenConns(1)
	var journalMode string
	if err := write.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&journalMode); err != nil {
		return nil, fmt.Errorf("启用 SQLite WAL: %w", err)
	}
	if journalMode != "wal" {
		return nil, fmt.Errorf("无法启用 SQLite WAL，实际日志模式为 %q", journalMode)
	}
	if err := migrate(ctx, write, migrations); err != nil {
		return nil, err
	}

	params.Set("mode", "ro")
	dsn.RawQuery = params.Encode()
	read, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 读连接池: %w", err)
	}
	read.SetMaxOpenConns(maxReadConnections)
	if err := read.PingContext(ctx); err != nil {
		return nil, errors.Join(fmt.Errorf("连接 SQLite 读连接池: %w", err), read.Close())
	}
	host.Defer(func() error { return errors.Join(read.Close(), write.Close()) })
	return &DB{Read: read, Write: write}, nil
}
