package llmapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/google/uuid"
)

const (
	modelIdleTimeout = 300 * time.Second
	maxSSEEventBytes = 1 << 20
)

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatChunk struct {
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Content string `json:"content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		Input  int32 `json:"prompt_tokens"`
		Output int32 `json:"completion_tokens"`
		Total  int32 `json:"total_tokens"`
	} `json:"usage"`
	Error *upstreamError `json:"error"`
}

type idleReader struct {
	reader io.Reader
	timer  *time.Timer
}

func (r idleReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		r.timer.Reset(modelIdleTimeout)
	}
	return n, err
}

func (h *handler) chatCompletions(ctx context.Context, request *modelsv1.ProviderChatRequest, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	provider, chat := request.GetProvider(), request.GetChat()
	if provider.GetConfig().GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	messages := make([]chatMessage, 0, len(chat.GetItems())+1)
	if prompt := chat.GetSystemPrompt(); prompt != "" {
		messages = append(messages, chatMessage{Role: "system", Content: prompt})
	}
	for _, item := range chat.GetItems() {
		message := item.GetMessage()
		if message == nil {
			continue
		}
		var role string
		switch message.GetRole() {
		case commonv1.MessageRole_MESSAGE_ROLE_USER:
			role = "user"
		case commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT:
			role = "assistant"
		default:
			return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
		}
		var text strings.Builder
		for _, content := range message.GetContent() {
			if content.GetText() == nil {
				return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
			}
			text.WriteString(content.GetText().GetText())
		}
		messages = append(messages, chatMessage{Role: role, Content: text.String()})
	}
	body, err := json.Marshal(struct {
		Model           string          `json:"model"`
		Messages        []chatMessage   `json:"messages"`
		Stream          bool            `json:"stream"`
		StreamOptions   map[string]bool `json:"stream_options"`
		MaxOutputTokens int32           `json:"max_completion_tokens,omitempty"`
	}{chat.GetModel().GetModelId(), messages, true, map[string]bool{"include_usage": true}, chat.GetMaxOutputTokens()})
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost,
		provider.GetConfig().GetBaseUrl()+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if key := provider.GetApiKey(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	timer := time.AfterFunc(modelIdleTimeout, func() { cancel(context.DeadlineExceeded) })
	defer timer.Stop()
	response, err := h.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return transportFailure(requestCtx, err, false), nil
	}
	defer func() { _ = response.Body.Close() }()
	stream := idleReader{response.Body, timer}
	if response.StatusCode != http.StatusOK {
		return classifyResponse(response, stream), nil
	}
	if mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type")); err != nil || mediaType != "text/event-stream" {
		return modelFailure(commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR, false), nil
	}
	return readChatStream(requestCtx, stream, chat.GetModel(), send)
}

func readChatStream(ctx context.Context, body io.Reader, model *commonv1.ModelRef, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxSSEEventBytes)
	var frame, answer strings.Builder
	var itemID string
	var finish commonv1.FinishReason
	var usage *commonv1.TokenUsage
	for scanner.Scan() {
		line := scanner.Text()
		if field, value, ok := strings.Cut(line, ":"); ok && field == "data" {
			if frame.Len()+len(value)+1 > maxSSEEventBytes {
				break
			}
			frame.WriteString(strings.TrimPrefix(value, " "))
			frame.WriteByte('\n')
		}
		if line != "" || frame.Len() == 0 {
			continue
		}
		data := strings.TrimSuffix(frame.String(), "\n")
		frame.Reset()
		if data == "[DONE]" {
			return completeChat(itemID, model, answer.String(), finish, usage, send)
		}
		var chunk chatChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			break
		}
		if chunk.Error != nil {
			return modelFailure(classifyUpstream(0, *chunk.Error), answer.Len() > 0), nil
		}
		if chunk.Usage != nil {
			usage = &commonv1.TokenUsage{InputTokens: chunk.Usage.Input, OutputTokens: chunk.Usage.Output, TotalTokens: chunk.Usage.Total}
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			if choice.FinishReason != "" {
				finish = finishReason(choice.FinishReason)
			}
			if choice.Delta.Content == "" {
				continue
			}
			if itemID == "" {
				id, err := uuid.NewV7()
				if err != nil {
					return nil, err
				}
				itemID = id.String()
				item := assistantItem(itemID, model, "")
				if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: item}}); err != nil {
					return nil, err
				}
			}
			answer.WriteString(choice.Delta.Content)
			if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemDelta{
				ItemDelta: &commonv1.ItemDelta{ItemId: itemID, Text: choice.Delta.Content},
			}}); err != nil {
				return nil, err
			}
		}
	}
	return transportFailure(ctx, scanner.Err(), answer.Len() > 0), nil
}

func completeChat(id string, model *commonv1.ModelRef, text string, reason commonv1.FinishReason, usage *commonv1.TokenUsage, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	if id != "" {
		item := assistantItem(id, model, text)
		item.Status = commonv1.ItemStatus_ITEM_STATUS_COMPLETED
		switch reason {
		case commonv1.FinishReason_FINISH_REASON_LENGTH:
			item.IncompleteReason = commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT
		case commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER:
			item.IncompleteReason = commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER
		}
		if item.IncompleteReason != commonv1.IncompleteReason_INCOMPLETE_REASON_UNSPECIFIED {
			item.Status = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE
		}
		if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}}); err != nil {
			return nil, err
		}
	}
	if usage != nil {
		if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_Usage{Usage: usage}}); err != nil {
			return nil, err
		}
	}
	return &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED, FinishReason: reason}, nil
}

func assistantItem(id string, model *commonv1.ModelRef, text string) *commonv1.ConversationItem {
	return &commonv1.ConversationItem{Id: id, Model: model, Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
		Role:    commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
		Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}},
	}}}
}

func finishReason(value string) commonv1.FinishReason {
	switch value {
	case "stop":
		return commonv1.FinishReason_FINISH_REASON_STOP
	case "length":
		return commonv1.FinishReason_FINISH_REASON_LENGTH
	case "tool_calls", "function_call":
		return commonv1.FinishReason_FINISH_REASON_TOOL_CALLS
	case "content_filter":
		return commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER
	default:
		return commonv1.FinishReason_FINISH_REASON_OTHER
	}
}
