package egress

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"

	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

func readSettings(ctx context.Context, db *sqlite.DB) (settings, error) {
	var s settings
	var address string
	err := db.Read.QueryRowContext(ctx, "SELECT mode, proxy_address, proxy_username, exceptions FROM settings WHERE id = 1").
		Scan(&s.mode, &address, &s.username, &s.exceptions)
	if err != nil {
		return settings{}, fmt.Errorf("读取出网设置: %w", err)
	}
	if address != "" {
		s.proxy, err = url.Parse(address)
		if err != nil {
			return settings{}, fmt.Errorf("已保存的代理地址无法解析")
		}
	}
	return s, nil
}

func writeSettings(ctx context.Context, tx *sql.Tx, s settings) error {
	var address string
	if s.proxy != nil {
		address = s.proxy.String()
	}
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET mode = ?, proxy_address = ?, proxy_username = ?, exceptions = ? WHERE id = 1",
		s.mode, address, s.username, s.exceptions); err != nil {
		return fmt.Errorf("写入出网设置: %w", err)
	}
	return nil
}
