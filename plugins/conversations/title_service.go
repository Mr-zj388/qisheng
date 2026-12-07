package conversations

import (
	"context"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
)

const (
	maxTitleLength      = 30
	fallbackTitleLength = 20
	titleTimeout        = 30 * time.Second
	titlePrompt         = "根据用户的提问生成一个便于识别会话的简短标题，使用提问的语言，不超过 30 个字。只输出单行标题。"
)

// generateTitle 使用插件上下文发起系统请求。生成期间会话仍可提问或改名。
func (s *service) generateTitle(current *session, model *commonv1.ModelRef, question string) {
	current.mu.Lock()
	alreadyNamed := current.state.GetTitle() != ""
	current.mu.Unlock()
	if alreadyNamed {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, titleTimeout)
	defer cancel()
	title := s.requestTitle(ctx, model, question)
	if title == "" {
		title = limitTitle(strings.TrimSpace(question), fallbackTitleLength)
	}
	current.mu.Lock()
	defer current.mu.Unlock()
	if current.state.GetTitle() != "" {
		return
	}
	if err := s.setTitle(current, title, conversationsv1.TitleSource_TITLE_SOURCE_AUTOMATIC); err != nil {
		s.logger.Error("保存自动生成的会话标题失败", "conversation_id", current.state.GetMetadata().GetId(), "error", err)
	}
}

func (s *service) requestTitle(ctx context.Context, model *commonv1.ModelRef, question string) string {
	stream, err := s.models.Chat(ctx, &modelsv1.ChatRequest{
		Model: model, Purpose: modelsv1.ChatPurpose_CHAT_PURPOSE_TITLE, SystemPrompt: titlePrompt,
		Items: []*commonv1.ConversationItem{userMessage("title-question", question)},
	})
	if err != nil {
		return ""
	}
	var title strings.Builder
	for {
		response, err := stream.Recv()
		if err != nil {
			return ""
		}
		event := response.GetEvent()
		if item := event.GetItemCompleted(); item.GetStatus() == commonv1.ItemStatus_ITEM_STATUS_COMPLETED {
			for _, part := range item.GetMessage().GetContent() {
				title.WriteString(part.GetText().GetText())
			}
		}
		if finished := event.GetRunFinished(); finished != nil {
			if finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
				return ""
			}
			return limitTitle(strings.Join(strings.Fields(title.String()), " "), maxTitleLength)
		}
	}
}

func limitTitle(title string, maxLength int) string {
	for index := range title {
		if maxLength == 0 {
			return title[:index]
		}
		maxLength--
	}
	return title
}

func (s *service) setTitle(current *session, title string, source conversationsv1.TitleSource) error {
	return s.append(current, &conversationsv1.ConversationEvent{
		Type: "title_set", Content: &conversationsv1.ConversationEvent_TitleSet{
			TitleSet: &conversationsv1.TitleSet{Title: title, Source: source},
		},
	}, false)
}
