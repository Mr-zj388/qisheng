package agents

import (
	"context"
	"fmt"

	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

const defaultAgentID = "019b0000-0000-7000-8000-000000000001"

func getDefaultAgent(ctx context.Context, db *sqlite.DB) (*agentsv1.Agent, error) {
	agent := &agentsv1.Agent{Id: defaultAgentID}
	if err := db.Read.QueryRowContext(ctx, "SELECT name, system_prompt, approval_mode FROM agents WHERE id = ?", defaultAgentID).
		Scan(&agent.Name, &agent.SystemPrompt, &agent.ApprovalMode); err != nil {
		return nil, fmt.Errorf("读取默认智能体: %w", err)
	}
	return agent, nil
}

func updateDefaultAgent(ctx context.Context, db *sqlite.DB, prompt string) error {
	result, err := db.Write.ExecContext(ctx, "UPDATE agents SET system_prompt = ? WHERE id = ?", prompt, defaultAgentID)
	if err != nil {
		return fmt.Errorf("更新默认智能体系统提示词: %w", err)
	}
	updated, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("取得默认智能体更新结果: %w", err)
	}
	if updated != 1 {
		return fmt.Errorf("更新系统提示词时找不到默认智能体")
	}
	return nil
}
