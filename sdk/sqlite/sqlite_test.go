package sqlite_test

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

//go:embed testdata
var migrations embed.FS

type databasePlugin struct {
	id    string
	start func(context.Context, sdk.Host) error
}

func (p databasePlugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: p.id,
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
		},
	}
}

func (p databasePlugin) Start(ctx context.Context, host sdk.Host) error { return p.start(ctx, host) }

func TestSQLiteMigrations(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "数据目录 #100%")
	files := migrationFiles(t, "ready")
	for _, name := range []string{"首次启动", "重复启动"} {
		var db *sqlite.DB
		t.Run(name, func(t *testing.T) {
			db = startDatabase(t, dataDir, files)
			ctx := t.Context()
			assertQuery(t, db.Read.QueryRowContext(ctx, "PRAGMA user_version"), 2)
			assertQuery(t, db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM entries"), 1)
			assertQuery(t, db.Read.QueryRowContext(ctx, "SELECT project_id FROM entries WHERE id = 'first'"), "default")
		})
		if db != nil {
			for _, pool := range []*sql.DB{db.Read, db.Write} {
				if err := pool.PingContext(t.Context()); err == nil {
					t.Error("插件卸载后数据库连接仍可用")
				}
			}
		}
	}
	for _, tc := range []struct {
		name, file, message string
	}{
		{"拒绝跳过版本号", "0002_create_entries.sql", "应以 \"0001_\" 开头"},
		{"拒绝打开版本更高的数据库", "0001_create_projects.sql", "SQLite 数据库版本 2 超出"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{"migrations/" + tc.file: {Data: []byte("SELECT 1;")}}
			plugin := databasePlugin{id: "journal", start: func(ctx context.Context, host sdk.Host) error {
				_, err := sqlite.Open(ctx, host, files)
				return err
			}}
			err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{plugin.id}}, plugintest.NewStorage(dataDir), plugin)
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("启动应失败并说明版本问题，得到 %v", err)
			}
		})
	}
}

func TestSQLiteMigrationRollback(t *testing.T) {
	dataDir := t.TempDir()
	broken := migrationFiles(t, "broken")
	plugin := databasePlugin{id: "journal", start: func(ctx context.Context, host sdk.Host) error {
		_, err := sqlite.Open(ctx, host, broken)
		return err
	}}
	err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{plugin.id}}, plugintest.NewStorage(dataDir), plugin)
	if err == nil || !strings.Contains(err.Error(), "关键插件 journal 启动失败") ||
		!strings.Contains(err.Error(), "0002_break_entries.sql") || !strings.Contains(err.Error(), "missing_entries") {
		t.Fatalf("启动失败应说明插件、迁移文件和 SQL 错误，得到 %v", err)
	}

	t.Run("检查失败后的数据库", func(t *testing.T) {
		// 恢复到只有第一版脚本的插件，已提交的迁移必须被跳过。
		files := fstest.MapFS{
			"migrations/0001_create_projects.sql": {Data: []byte("SELECT * FROM must_not_run_again;")},
		}
		db := startDatabase(t, dataDir, files)
		ctx := t.Context()
		assertQuery(t, db.Read.QueryRowContext(ctx, "PRAGMA user_version"), 1)
		assertQuery(t, db.Read.QueryRowContext(ctx, "SELECT name FROM projects WHERE id = 'default'"), "initial")
		assertQuery(t, db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_schema WHERE name = 'unfinished_entries'"), 0)
	})
	t.Run("修复迁移后重试", func(t *testing.T) {
		db := startDatabase(t, dataDir, migrationFiles(t, "ready"))
		assertQuery(t, db.Read.QueryRowContext(t.Context(), "PRAGMA user_version"), 2)
		assertQuery(t, db.Read.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM entries"), 1)
	})
}

func TestSQLiteConcurrentReadsAndWrites(t *testing.T) {
	db := startDatabase(t, t.TempDir(), migrationFiles(t, "ready"))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	for _, pool := range []*sql.DB{db.Read, db.Write} {
		assertQuery(t, pool.QueryRowContext(ctx, "PRAGMA journal_mode"), "wal")
		assertQuery(t, pool.QueryRowContext(ctx, "PRAGMA foreign_keys"), 1)
		assertQuery(t, pool.QueryRowContext(ctx, "PRAGMA busy_timeout"), 5000)
	}
	if _, err := db.Write.ExecContext(ctx, "INSERT INTO entries VALUES ('invalid', 'missing')"); err == nil ||
		!strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("写连接应拒绝无效外键，得到 %v", err)
	}
	if _, err := db.Read.ExecContext(ctx, "DELETE FROM entries"); err == nil {
		t.Fatal("读连接池接受了写入")
	}

	// 保持已建立的读快照，同时让其他连接读取并提交多次写入。
	snapshot, err := db.Read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := snapshot.Rollback(); err != nil {
			t.Error(err)
		}
	}()
	assertQuery(t, snapshot.QueryRowContext(ctx, "SELECT COUNT(*) FROM entries"), 1)

	const workers, iterations = 8, 20
	failures := make(chan error, 2*workers)
	var group sync.WaitGroup
	for worker := range workers {
		group.Go(func() {
			for i := range iterations {
				id := fmt.Sprintf("entry-%d-%d", worker, i)
				if _, err := db.Write.ExecContext(ctx, "INSERT INTO entries VALUES (?, 'default')", id); err != nil {
					failures <- fmt.Errorf("并发写入: %w", err)
					return
				}
			}
		})
		group.Go(func() {
			for range iterations {
				var count int
				if err := db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM entries").Scan(&count); err != nil {
					failures <- fmt.Errorf("并发读取: %w", err)
					return
				}
			}
		})
	}
	group.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	assertQuery(t, snapshot.QueryRowContext(ctx, "SELECT COUNT(*) FROM entries"), 1)
	assertQuery(t, db.Read.QueryRowContext(ctx, "SELECT COUNT(*) FROM entries"), 1+workers*iterations)
}

func migrationFiles(t *testing.T, name string) fs.FS {
	t.Helper()
	files, err := fs.Sub(migrations, "testdata/"+name)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func startDatabase(t *testing.T, dir string, files fs.FS) *sqlite.DB {
	t.Helper()
	var db *sqlite.DB
	plugin := databasePlugin{id: "journal", start: func(ctx context.Context, host sdk.Host) error {
		var err error
		db, err = sqlite.Open(ctx, host, files)
		return err
	}}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{plugin.id}}, plugintest.NewStorage(dir), plugin); err != nil {
		t.Fatal(err)
	}
	return db
}

func assertQuery[T comparable](t *testing.T, row *sql.Row, want T) {
	t.Helper()
	var got T
	if err := row.Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("查询结果为 %v，期望 %v", got, want)
	}
}
