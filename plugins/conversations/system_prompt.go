package conversations

import (
	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
)

// appendSystemPromptChange 与运行开始事件共用会话写入锁。
func (s *service) appendSystemPromptChange(current *session, runID string, agent *agentsv1.Agent) error {
	if agent.GetId() == "" || current.systemPrompt == nil || *current.systemPrompt == agent.GetSystemPrompt() {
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

func (c *session) applySystemPrompt(record *conversationsv1.ConversationEvent) {
	if change := record.GetSystemPromptChanged(); change != nil {
		c.systemPrompt = new(change.GetSystemPrompt())
	} else if start := record.GetRun().GetRunStarted(); start.GetAgentId() != "" {
		// 运行快照也为曳光弹写出的会话日志提供基线。
		c.systemPrompt = new(start.GetSystemPrompt())
	}
}
