package llmapi

import (
	"bufio"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	"github.com/google/uuid"
)

type anthropicEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Usage json.RawMessage `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		Thinking  string `json:"thinking"`
		Signature string `json:"signature"`
		Data      string `json:"data"`
	} `json:"content_block"`
	Delta struct {
		Type       string `json:"type"`
		Text       string `json:"text"`
		Thinking   string `json:"thinking"`
		Signature  string `json:"signature"`
		StopReason string `json:"stop_reason"`
	} `json:"delta"`
	Usage json.RawMessage `json:"usage"`
	Error upstreamError   `json:"error"`
}

type anthropicBlock struct {
	kind      string
	index     int
	id        string
	text      strings.Builder
	signature strings.Builder
	redacted  string
}

type anthropicUsage struct {
	Input      int64 `json:"input_tokens"`
	Output     int64 `json:"output_tokens"`
	CacheRead  int64 `json:"cache_read_input_tokens"`
	CacheWrite int64 `json:"cache_creation_input_tokens"`
}

func readAnthropicStream(ctx context.Context, response *http.Response, model *commonv1.ModelRef, timer *time.Timer, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), maxSSEEventBytes)
	var frame strings.Builder
	var block, lastText *anthropicBlock
	var usage *anthropicUsage
	var finish commonv1.FinishReason
	var started, hasOutput bool

events:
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
		var event anthropicEvent
		if err := json.Unmarshal([]byte(frame.String()), &event); err != nil || event.Type == "" {
			break
		}
		frame.Reset()
		// 与 Chat Completions 一致，拒绝在空闲时限到期后才收到的事件。
		if !timer.Stop() {
			return modelFailure(commonv1.ModelErrorCode_MODEL_TIMEOUT, hasOutput), nil
		}
		timer.Reset(modelIdleTimeout)
		if event.Type == "ping" {
			continue
		}
		if event.Type == "error" {
			return anthropicFailure(response.Header, 0, event.Error, hasOutput), nil
		}
		var rawUsage json.RawMessage
		switch event.Type {
		case "message_start":
			if started {
				break events
			}
			started = true
			rawUsage = event.Message.Usage
		case "content_block_start":
			if !started || block != nil || event.Index < 0 || event.ContentBlock.Type == "" {
				break events
			}
			if lastText != nil {
				if err := lastText.complete(model, commonv1.FinishReason_FINISH_REASON_STOP, send); err != nil {
					return nil, err
				}
				lastText = nil
			}
			block = &anthropicBlock{kind: event.ContentBlock.Type, index: event.Index, redacted: event.ContentBlock.Data}
			emitted, err := block.start(event, model, send)
			if err != nil {
				return nil, err
			}
			hasOutput = hasOutput || emitted
		case "content_block_delta":
			if block == nil || block.index != event.Index {
				break events
			}
			emitted, err := block.delta(event, send)
			if err != nil {
				return nil, err
			}
			hasOutput = hasOutput || emitted
		case "content_block_stop":
			if block == nil || block.index != event.Index {
				break events
			}
			if block.kind == "text" {
				// 末尾文本的完成状态由随后的 stop_reason 决定。
				lastText = block
			} else if block.id != "" {
				if err := block.complete(model, finish, send); err != nil {
					return nil, err
				}
				hasOutput = true
			}
			block = nil
		case "message_delta":
			if !started || block != nil {
				break events
			}
			if event.Delta.StopReason != "" {
				finish = anthropicFinishReason(event.Delta.StopReason)
			}
			rawUsage = event.Usage
		case "message_stop":
			if block != nil || finish == commonv1.FinishReason_FINISH_REASON_UNSPECIFIED {
				break events
			}
			var tokens *commonv1.TokenUsage
			if usage != nil {
				tokens = usage.tokens()
				if tokens == nil {
					break events
				}
			}
			if lastText != nil {
				return completeChat(lastText.id, model, lastText.text.String(), finish, tokens, send)
			}
			return completeChat("", model, "", finish, tokens, send)
		}
		if len(rawUsage) != 0 && string(rawUsage) != "null" {
			if usage == nil {
				usage = new(anthropicUsage)
			}
			// message_delta 为累计值，且可以只包含发生变化的字段。
			if err := json.Unmarshal(rawUsage, usage); err != nil {
				break
			}
		}
	}
	return transportFailure(ctx, scanner.Err(), hasOutput), nil
}

func (b *anthropicBlock) start(event anthropicEvent, model *commonv1.ModelRef, send func(*commonv1.RunEvent) error) (bool, error) {
	if b.kind != "text" && b.kind != "thinking" && b.kind != "redacted_thinking" {
		return false, nil
	}
	id, err := uuid.NewV7()
	if err != nil {
		return false, err
	}
	b.id = id.String()
	item := assistantItem(b.id, model, "")
	if b.kind != "text" {
		item.Content = &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{}}
	}
	if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: item}}); err != nil {
		return false, err
	}
	b.signature.WriteString(event.ContentBlock.Signature)
	return b.appendText(event.ContentBlock.Text, event.ContentBlock.Thinking, send)
}

func (b *anthropicBlock) delta(event anthropicEvent, send func(*commonv1.RunEvent) error) (bool, error) {
	switch event.Delta.Type {
	case "text_delta":
		return b.appendText(event.Delta.Text, "", send)
	case "thinking_delta":
		return b.appendText("", event.Delta.Thinking, send)
	case "signature_delta":
		if b.kind == "thinking" {
			b.signature.WriteString(event.Delta.Signature)
		}
	}
	return false, nil
}

func (b *anthropicBlock) appendText(text, thinking string, send func(*commonv1.RunEvent) error) (bool, error) {
	var delta *commonv1.ItemDelta
	switch {
	case b.kind == "text" && text != "":
		b.text.WriteString(text)
		delta = &commonv1.ItemDelta{ItemId: b.id, Text: text}
	case b.kind == "thinking" && thinking != "":
		b.text.WriteString(thinking)
		delta = &commonv1.ItemDelta{ItemId: b.id, Thinking: thinking}
	default:
		return false, nil
	}
	return true, send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemDelta{ItemDelta: delta}})
}

func (b *anthropicBlock) complete(model *commonv1.ModelRef, reason commonv1.FinishReason, send func(*commonv1.RunEvent) error) error {
	if b.kind == "text" {
		_, err := completeChat(b.id, model, b.text.String(), reason, nil, send)
		return err
	}
	opaque, err := json.Marshal(anthropicThinkingData{Type: b.kind, Signature: b.signature.String(), Data: b.redacted})
	if err != nil {
		return err
	}
	item := &commonv1.ConversationItem{
		Id: b.id, Model: model, Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
		ProviderData: &commonv1.ProviderData{Model: model, Data: opaque},
		Content:      &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: b.text.String()}},
	}
	return send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}})
}

func (u *anthropicUsage) tokens() *commonv1.TokenUsage {
	var total int64
	for _, count := range []int64{u.Input, u.Output, u.CacheRead, u.CacheWrite} {
		if count < 0 || count > math.MaxInt32-total {
			return nil
		}
		total += count
	}
	return &commonv1.TokenUsage{
		InputTokens: int32(total - u.Output), OutputTokens: int32(u.Output),
		TotalTokens: int32(total), CachedInputTokens: int32(u.CacheRead),
	}
}

func anthropicFinishReason(reason string) commonv1.FinishReason {
	switch reason {
	case "end_turn", "stop_sequence":
		return commonv1.FinishReason_FINISH_REASON_STOP
	case "max_tokens", "model_context_window_exceeded":
		return commonv1.FinishReason_FINISH_REASON_LENGTH
	case "tool_use":
		return commonv1.FinishReason_FINISH_REASON_TOOL_CALLS
	case "refusal":
		return commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER
	default:
		return commonv1.FinishReason_FINISH_REASON_OTHER
	}
}

func classifyAnthropicResponse(response *http.Response) *commonv1.RunFinished {
	return anthropicFailure(response.Header, response.StatusCode, readUpstreamError(response), false)
}

func anthropicFailure(headers http.Header, status int, upstream upstreamError, hasOutput bool) *commonv1.RunFinished {
	code := classifyUpstream(status, upstream)
	switch upstream.Type {
	case "overloaded_error", "api_error":
		code = commonv1.ModelErrorCode_MODEL_SERVER_ERROR
	case "permission_error":
		code = commonv1.ModelErrorCode_MODEL_AUTH_FAILED
	case "not_found_error":
		code = commonv1.ModelErrorCode_MODEL_NOT_FOUND
	case "invalid_request_error":
		message := strings.ToLower(upstream.Message)
		if strings.Contains(message, "prompt is too long") || strings.Contains(message, "exceed the context window") ||
			strings.Contains(message, "exceeds the context window") || strings.Contains(message, "input token length too long") {
			code = commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW
		} else if strings.Contains(message, "credit balance is too low") {
			code = commonv1.ModelErrorCode_MODEL_QUOTA_EXCEEDED
		}
	}
	if status == http.StatusRequestEntityTooLarge || upstream.Type == "request_too_large" {
		// 413 是请求字节上限，与模型上下文错误分开报告。
		code = commonv1.ModelErrorCode_MODEL_INVALID_REQUEST
	}
	finished := modelFailure(code, hasOutput)
	if finished.GetError().GetRetryable() {
		finished.Error.RetryAfterMs = retryAfter(headers.Get("Retry-After"), time.Now())
	}
	return finished
}
