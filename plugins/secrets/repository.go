package secrets

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

type repository struct {
	db *sqlite.DB
}

func (r repository) insertSecret(ctx context.Context, key secretKey, ciphertext []byte) error {
	return r.execWrite(ctx, errSecretExists, `
		INSERT INTO secrets (plugin_id, name, ciphertext) VALUES (?, ?, ?)
		ON CONFLICT (plugin_id, name) DO NOTHING
	`, key.pluginID, key.name, ciphertext)
}

func (r repository) updateSecret(ctx context.Context, key secretKey, ciphertext []byte) error {
	return r.execWrite(ctx, errSecretNotFound, `
		UPDATE secrets SET ciphertext = ? WHERE plugin_id = ? AND name = ?
	`, ciphertext, key.pluginID, key.name)
}

func (r repository) deleteSecret(ctx context.Context, key secretKey) error {
	return r.execWrite(ctx, errSecretNotFound, "DELETE FROM secrets WHERE plugin_id = ? AND name = ?", key.pluginID, key.name)
}

func (r repository) execWrite(ctx context.Context, noChange error, query string, args ...any) error {
	result, err := r.db.Write.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("写入密钥数据库: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("取得密钥写入结果: %w", err)
	}
	if changed == 0 {
		return noChange
	}
	return nil
}

func (r repository) getSecretCiphertext(ctx context.Context, key secretKey) ([]byte, error) {
	var ciphertext []byte
	err := r.db.Read.QueryRowContext(ctx, "SELECT ciphertext FROM secrets WHERE plugin_id = ? AND name = ?",
		key.pluginID, key.name).Scan(&ciphertext)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errSecretNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("读取密钥密文: %w", err)
	}
	return ciphertext, nil
}

func (r repository) findSecretNames(ctx context.Context, pluginID string) ([]string, error) {
	rows, err := r.db.Read.QueryContext(ctx, "SELECT name FROM secrets WHERE plugin_id = ? ORDER BY name", pluginID)
	if err != nil {
		return nil, fmt.Errorf("查询密钥名称: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, errors.Join(fmt.Errorf("读取密钥名称: %w", err), rows.Close())
		}
		names = append(names, name)
	}
	// 读到结果集末尾时 Next 自动关闭结果集，关闭错误也由 Err 返回。
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历密钥名称: %w", err)
	}
	return names, nil
}
