package tools

import (
	"context"
	"fmt"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const timestampLayout = "2006-01-02T15:04:05.000Z"

func (h *handler) findDefaultMode(ctx context.Context) (commonv1.ApprovalMode, error) {
	var mode commonv1.ApprovalMode
	if err := h.db.Read.QueryRowContext(ctx, "SELECT approval_mode FROM settings WHERE id=1").Scan(&mode); err != nil {
		return 0, fmt.Errorf("读取全局审批模式: %w", err)
	}
	return mode, nil
}

func (h *handler) insertApprovalRule(ctx context.Context, r *toolsv1.ApprovalRule, key ruleKey) error {
	var stamp string
	// 重放同一审批决定时保留原 ID，外部工具更名后仍按稳定来源识别。
	err := h.db.Write.QueryRowContext(ctx,
		"INSERT INTO approval_rules (id, scope, target, identity, created_at) VALUES (?, ?, ?, ?, ?) "+
			"ON CONFLICT(scope, identity) DO UPDATE SET target=excluded.target RETURNING id, created_at",
		r.GetId(), r.GetScope(), r.GetTarget(), key.identity, r.GetCreatedAt().AsTime().Format(timestampLayout)).Scan(&r.Id, &stamp)
	if err != nil {
		return fmt.Errorf("保存放行规则: %w", err)
	}
	created, err := time.Parse(timestampLayout, stamp)
	if err != nil {
		return fmt.Errorf("解析规则创建时间: %w", err)
	}
	r.CreatedAt = timestamppb.New(created)
	return nil
}

func (h *handler) findApprovalRules(ctx context.Context) ([]*toolsv1.ApprovalRule, map[ruleKey]bool, error) {
	rows, err := h.db.Read.QueryContext(ctx, "SELECT id,scope,target,identity,created_at FROM approval_rules ORDER BY id")
	if err != nil {
		return nil, nil, fmt.Errorf("查询放行规则: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var rules []*toolsv1.ApprovalRule
	keys := make(map[ruleKey]bool)
	for rows.Next() {
		r := &toolsv1.ApprovalRule{}
		var identity, stamp string
		if err := rows.Scan(&r.Id, &r.Scope, &r.Target, &identity, &stamp); err != nil {
			return nil, nil, fmt.Errorf("读取放行规则: %w", err)
		}
		created, err := time.Parse(timestampLayout, stamp)
		if err != nil {
			return nil, nil, fmt.Errorf("解析规则创建时间: %w", err)
		}
		r.CreatedAt = timestamppb.New(created)
		rules = append(rules, r)
		keys[ruleKey{r.GetScope(), identity}] = true
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("读取放行规则列表: %w", err)
	}
	return rules, keys, nil
}

func (h *handler) deleteApprovalRule(ctx context.Context, id string) error {
	result, err := h.db.Write.ExecContext(ctx, "DELETE FROM approval_rules WHERE id=?", id)
	if err != nil {
		return fmt.Errorf("撤销放行规则: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取放行规则撤销结果: %w", err)
	}
	if n == 0 {
		return errRuleNotFound
	}
	return nil
}

func (h *handler) updateDefaultMode(ctx context.Context, mode commonv1.ApprovalMode) error {
	if _, err := h.db.Write.ExecContext(ctx, "UPDATE settings SET approval_mode=? WHERE id=1", mode); err != nil {
		return fmt.Errorf("保存全局审批模式: %w", err)
	}
	return nil
}
