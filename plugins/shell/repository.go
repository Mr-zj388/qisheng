package shell

import (
	"context"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

type repository struct {
	db *sqlite.DB
}

func (r repository) findThemePreference(ctx context.Context) (string, error) {
	// 迁移已写入唯一的主题偏好记录，读不到时沿用数据库错误。
	var preference string
	if err := r.db.Read.QueryRowContext(ctx, "SELECT preference FROM theme_preferences WHERE id = 1").Scan(&preference); err != nil {
		return "", fmt.Errorf("读取主题偏好: %w", err)
	}
	return preference, nil
}

func (r repository) updateThemePreference(ctx context.Context, preference string) error {
	if _, err := r.db.Write.ExecContext(ctx, "UPDATE theme_preferences SET preference = ? WHERE id = 1", preference); err != nil {
		return fmt.Errorf("更新主题偏好: %w", err)
	}
	return nil
}
