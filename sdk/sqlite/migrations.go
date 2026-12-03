package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

const migrationsDir = "migrations"

func migrate(ctx context.Context, db *sql.DB, files fs.FS) error {
	entries, err := fs.ReadDir(files, migrationsDir)
	if err != nil {
		return fmt.Errorf("读取 SQLite 迁移目录: %w", err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".sql") {
			continue
		}
		prefix := fmt.Sprintf("%04d_", len(names)+1)
		if !strings.HasPrefix(name, prefix) || len(name) == len(prefix)+len(".sql") {
			return fmt.Errorf("SQLite 迁移 %q 应以 %q 开头并带有名称", name, prefix)
		}
		names = append(names, name)
	}

	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("读取 SQLite 迁移版本: %w", err)
	}
	if version < 0 || version > len(names) {
		return fmt.Errorf("SQLite 数据库版本 %d 超出当前支持的范围 0–%d", version, len(names))
	}
	for _, name := range names[version:] {
		script, err := fs.ReadFile(files, path.Join(migrationsDir, name))
		if err != nil {
			return fmt.Errorf("读取 SQLite 迁移 %q: %w", name, err)
		}
		version++
		if err := applyMigration(ctx, db, version, string(script)); err != nil {
			return fmt.Errorf("执行 SQLite 迁移 %q: %w", name, err)
		}
	}
	return nil
}

func applyMigration(ctx context.Context, db *sql.DB, version int, script string) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) {
			err = errors.Join(err, fmt.Errorf("回滚 SQLite 迁移: %w", rollbackErr))
		}
	}()
	if _, err := tx.ExecContext(ctx, script); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version)); err != nil {
		return err
	}
	return tx.Commit()
}
