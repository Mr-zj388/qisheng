package conversations

import (
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
)

// appendSystemPromptChange 与运行开始事件共用会话写入锁。
func (s *service) appendSystemPromptChange(current *session, runID string, agent *agentsv1.Agent) error {
	prompt := current.selectedBranch().systemPrompt
	if agent.GetId() == "" || prompt == nil || *prompt == agent.GetSystemPrompt() {
		return nil
	}
	return s.append(current, &conversationsv1.ConversationEvent{
		Type: "system_prompt_changed", RunId: runID,
		Content: &conversationsv1.ConversationEvent_SystemPromptChanged{
			SystemPromptChanged: &conversationsv1.SystemPromptChanged{
				AgentId: agent.GetId(), SystemPrompt: agent.GetSystemPrompt(),
			},
		},
	}, false)
}
