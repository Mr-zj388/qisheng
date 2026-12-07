package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

const dbTimeFormat = "2006-01-02T15:04:05.000Z"

type repository struct{ db *sqlite.DB }

func (r repository) insertLoginToken(ctx context.Context, hash [32]byte, client commonv1.ClientKind, now time.Time) error {
	if _, err := r.db.Write.ExecContext(ctx, "DELETE FROM login_tokens WHERE expires_at <= ?", now.UTC().Format(dbTimeFormat)); err != nil {
		return fmt.Errorf("清理过期登录令牌: %w", err)
	}
	if _, err := r.db.Write.ExecContext(ctx, "DELETE FROM login_sessions WHERE last_active_at <= ?",
		now.Add(-sessionIdleTTL).UTC().Format(dbTimeFormat)); err != nil {
		return fmt.Errorf("清理过期登录会话: %w", err)
	}
	if _, err := r.db.Write.ExecContext(ctx, "INSERT INTO login_tokens (token_hash, client, expires_at) VALUES (?, ?, ?)",
		hash[:], client, now.Add(loginTokenTTL).UTC().Format(dbTimeFormat)); err != nil {
		return fmt.Errorf("保存登录令牌: %w", err)
	}
	return nil
}

func (r repository) exchangeLoginToken(ctx context.Context, tokenHash, sessionHash [32]byte, now func() time.Time) (commonv1.ClientKind, error) {
	tx, err := r.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开始登录兑换事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 消费令牌和保存登录会话原子提交，两个并发兑换最多一个成功。
	at := now().UTC().Format(dbTimeFormat)
	var client commonv1.ClientKind
	err = tx.QueryRowContext(ctx, "DELETE FROM login_tokens WHERE token_hash = ? AND expires_at > ? RETURNING client",
		tokenHash[:], at).Scan(&client)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, invalidToken
	}
	if err != nil {
		return 0, fmt.Errorf("消费登录令牌: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO login_sessions (token_hash, client, last_active_at) VALUES (?, ?, ?)",
		sessionHash[:], client, at); err != nil {
		return 0, fmt.Errorf("保存登录会话: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("提交登录兑换: %w", err)
	}
	return client, nil
}

func (r repository) updateLoginSessionActivity(ctx context.Context, hash [32]byte, now time.Time) (commonv1.ClientKind, error) {
	var client commonv1.ClientKind
	err := r.db.Write.QueryRowContext(ctx, `
		UPDATE login_sessions SET last_active_at = max(last_active_at, ?)
		WHERE token_hash = ? AND last_active_at > ?
		RETURNING client
	`, now.UTC().Format(dbTimeFormat), hash[:], now.Add(-sessionIdleTTL).UTC().Format(dbTimeFormat)).Scan(&client)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, invalidSession
	}
	if err != nil {
		return 0, fmt.Errorf("校验登录会话: %w", err)
	}
	return client, nil
}
