package conversations

import (
	"context"
	"slices"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/proto"
)

const (
	maxTitleLength      = 30
	fallbackTitleLength = 20
	titleTimeout        = 30 * time.Second
	titleOutputBudget   = 256
	titlePrompt         = "根据用户的提问生成一个便于识别会话的简短标题，使用提问的语言，不超过 30 个字。只输出单行标题。"
)

// generateTitle 使用插件上下文发起系统请求。生成期间会话仍可提问或改名。
func (s *service) generateTitle(current *session, ref *commonv1.ModelRef, question *conversationsv1.ConversationEvent) {
	ctx, cancel := context.WithTimeout(s.ctx, titleTimeout)
	defer cancel()
	model, err := s.conversationModel(ctx, ref)
	current.lockWrite()
	if current.state.GetTitle() != "" {
		current.unlockWrite()
		return
	}
	var request *modelsv1.ChatRequest
	if err == nil && model != nil {
		capabilities := model.GetCapabilities()
		request = &modelsv1.ChatRequest{
			Model: model.GetRef(), Purpose: modelsv1.ChatPurpose_CHAT_PURPOSE_TITLE, SystemPrompt: titlePrompt,
			NewUserItemId:   "",
			Items:           []*commonv1.ConversationItem{stripImagesForTitle(question.GetQuestion().GetItem())},
			MaxOutputTokens: min(capabilities.GetMaxOutputTokens(), titleOutputBudget),
			ThinkingLevel:   titleThinkingLevel(capabilities.GetThinkingLevels()),
		}
		record := &conversationsv1.ConversationEvent{
			Type: "title_requested", Content: &conversationsv1.ConversationEvent_TitleRequested{
				TitleRequested: &conversationsv1.TitleRequested{
					Model: request.GetModel(), Purpose: "title", SystemPrompt: request.GetSystemPrompt(),
					QuestionEventId: question.GetId(), MaxOutputTokens: request.GetMaxOutputTokens(),
					ThinkingLevel: request.GetThinkingLevel(),
				},
			},
		}
		if err := s.append(current, record, false); err != nil {
			s.logger.Error("保存会话标题请求失败", "conversation_id", current.state.GetMetadata().GetId(), "error", err)
			current.unlockWrite()
			return
		}
	}
	current.unlockWrite()

	var title string
	if request != nil {
		title = s.requestTitle(ctx, request)
	}
	if title == "" {
		title = fallbackTitle(question)
	}
	current.lockWrite()
	defer current.unlockWrite()
	if current.state.GetTitle() != "" {
		return
	}
	if err := s.append(current, titleRecord(title, conversationsv1.TitleSource_TITLE_SOURCE_AUTOMATIC), false); err != nil {
		s.logger.Error("保存自动生成的会话标题失败", "conversation_id", current.state.GetMetadata().GetId(), "error", err)
	}
}

func (s *service) requestTitle(ctx context.Context, request *modelsv1.ChatRequest) string {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := s.models.Chat(ctx, request)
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

func titleThinkingLevel(levels []string) string {
	for _, level := range []string{"none", "off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if slices.Contains(levels, level) {
			return level
		}
	}
	return ""
}

func stripImagesForTitle(item *commonv1.ConversationItem) *commonv1.ConversationItem {
	cloned := proto.CloneOf(item)
	msg := cloned.GetMessage()
	if msg == nil {
		return cloned
	}
	for i, part := range msg.Content {
		if part.GetImage() != nil {
			msg.Content[i] = textContent("[图片]")
		}
	}
	return cloned
}

func fallbackTitle(question *conversationsv1.ConversationEvent) string {
	var text strings.Builder
	hasImage := false
	for _, part := range question.GetQuestion().GetItem().GetMessage().GetContent() {
		if part.GetImage() != nil {
			hasImage = true
		}
		text.WriteString(part.GetText().GetText())
	}
	if title := limitTitle(strings.TrimSpace(text.String()), fallbackTitleLength); title != "" {
		return title
	}
	if hasImage {
		return "图片提问"
	}
	return ""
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

func titleRecord(title string, source conversationsv1.TitleSource) *conversationsv1.ConversationEvent {
	return &conversationsv1.ConversationEvent{
		Type: "title_set", Content: &conversationsv1.ConversationEvent_TitleSet{
			TitleSet: &conversationsv1.TitleSet{Title: title, Source: source},
		},
	}
}
