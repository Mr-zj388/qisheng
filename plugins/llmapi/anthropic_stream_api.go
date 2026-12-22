package llmapi

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/google/uuid"
)

type anthropicEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Usage json.RawMessage `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Input     json.RawMessage `json:"input"`
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		Thinking  string          `json:"thinking"`
		Signature string          `json:"signature"`
		Data      string          `json:"data"`
	} `json:"content_block"`
	Delta struct {
		PartialJSON string `json:"partial_json"`
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage json.RawMessage `json:"usage"`
	Error upstreamError   `json:"error"`
}

type anthropicBlock struct {
	tool      *streamedTool
	input     json.RawMessage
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
	active := make(map[int]*anthropicBlock)
	var blocks []*anthropicBlock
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
			if !started || active[event.Index] != nil || finish != commonv1.FinishReason_FINISH_REASON_UNSPECIFIED ||
				event.Index < 0 || event.ContentBlock.Type == "" {
				break events
			}
			if event.ContentBlock.Type == "tool_use" && (event.ContentBlock.Name == "" || event.ContentBlock.ID == "") {
				break events
			}
			block := &anthropicBlock{kind: event.ContentBlock.Type, index: event.Index, redacted: event.ContentBlock.Data}
			active[event.Index] = block
			emitted, err := block.start(event, model, send)
			if err != nil {
				return nil, err
			}
			hasOutput = hasOutput || emitted
		case "content_block_delta":
			block := active[event.Index]
			if block == nil {
				break events
			}
			emitted, err := block.delta(event, send)
			if err != nil {
				return nil, err
			}
			hasOutput = hasOutput || emitted
		case "content_block_stop":
			block := active[event.Index]
			if block == nil {
				break events
			}
			if block.tool != nil && block.tool.arguments.Len() == 0 {
				raw := string(block.input)
				if raw == "" {
					raw = "{}"
				}
				if err := block.tool.appendArguments(raw, send); err != nil {
					return nil, err
				}
			}
			if block.id != "" || block.tool != nil {
				if block.signature.Len() > 0 {
					// 停止或崩溃恢复时，仅回放已收到块结束事件的签名。
					if err := block.sendReplayDelta(anthropicThinkingData{Type: "thinking"}, send); err != nil {
						return nil, err
					}
				}
				blocks = append(blocks, block)
			}
			delete(active, event.Index)
		case "message_delta":
			if !started || len(active) != 0 {
				break events
			}
			if event.Delta.StopReason != "" {
				finish = anthropicFinishReason(event.Delta.StopReason)
			}
			rawUsage = event.Usage
		case "message_stop":
			if len(active) != 0 || finish == commonv1.FinishReason_FINISH_REASON_UNSPECIFIED {
				break events
			}
			var tokens *commonv1.TokenUsage
			if usage != nil {
				tokens = usage.tokens()
				if tokens == nil {
					break events
				}
			}
			slices.SortStableFunc(blocks, func(a, b *anthropicBlock) int { return cmp.Compare(a.index, b.index) })
			for index, finished := range blocks {
				reason := commonv1.FinishReason_FINISH_REASON_STOP
				if index == len(blocks)-1 {
					reason = finish
				}
				if err := finished.complete(model, reason, send); err != nil {
					return nil, err
				}
			}
			if tokens != nil {
				if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_Usage{Usage: tokens}}); err != nil {
					return nil, err
				}
			}
			return &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED, FinishReason: finish}, nil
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
	if b.kind == "tool_use" {
		b.input = event.ContentBlock.Input
		b.tool = &streamedTool{model: model, name: event.ContentBlock.Name, replay: toolReplay{ToolCallID: event.ContentBlock.ID}}
		return true, b.tool.appendArguments("", send)
	}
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
		item = thinkingItem(b.id, model, "")
		item.ProviderData = &commonv1.ProviderData{Model: model}
		if b.redacted != "" {
			opaque, err := json.Marshal(anthropicThinkingData{Type: b.kind, Data: b.redacted})
			if err != nil {
				return false, err
			}
			item.ProviderData.Data = append(opaque, '\n')
		}
	}
	if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: item}}); err != nil {
		return false, err
	}
	emitted, err := b.appendText(event.ContentBlock.Text, event.ContentBlock.Thinking, send)
	if err != nil {
		return false, err
	}
	if b.kind == "thinking" && event.ContentBlock.Signature != "" {
		b.signature.WriteString(event.ContentBlock.Signature)
		return true, b.sendReplayDelta(anthropicThinkingData{Type: "thinking", Signature: event.ContentBlock.Signature, Pending: true}, send)
	}
	return emitted || b.redacted != "", nil
}

func (b *anthropicBlock) delta(event anthropicEvent, send func(*commonv1.RunEvent) error) (bool, error) {
	switch event.Delta.Type {
	case "input_json_delta":
		if b.tool != nil {
			return true, b.tool.appendArguments(event.Delta.PartialJSON, send)
		}
	case "text_delta":
		return b.appendText(event.Delta.Text, "", send)
	case "thinking_delta":
		return b.appendText("", event.Delta.Thinking, send)
	case "signature_delta":
		if b.kind == "thinking" && event.Delta.Signature != "" {
			b.signature.WriteString(event.Delta.Signature)
			return true, b.sendReplayDelta(anthropicThinkingData{Type: "thinking", Signature: event.Delta.Signature, Pending: true}, send)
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
	if b.tool != nil {
		return b.tool.complete(reason, send)
	}
	item := assistantItem(b.id, model, b.text.String())
	if b.kind != "text" {
		item = thinkingItem(b.id, model, b.text.String())
		opaque, err := json.Marshal(anthropicThinkingData{Type: b.kind, Signature: b.signature.String(), Data: b.redacted})
		if err != nil {
			return err
		}
		item.ProviderData = &commonv1.ProviderData{Model: model, Data: opaque}
	}
	markStreamItemFinished(item, reason)
	return send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}})
}

func (b *anthropicBlock) sendReplayDelta(data anthropicThinkingData, send func(*commonv1.RunEvent) error) error {
	opaque, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemDelta{
		ItemDelta: &commonv1.ItemDelta{ItemId: b.id, ProviderDataDelta: append(opaque, '\n')},
	}})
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
