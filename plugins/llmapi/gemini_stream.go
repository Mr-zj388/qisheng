package llmapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	"github.com/google/uuid"
)

type geminiChunk struct {
	Candidates []struct {
		Index        int           `json:"index"`
		Content      geminiContent `json:"content"`
		FinishReason string        `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Usage *struct {
		Input    int32 `json:"promptTokenCount"`
		Output   int32 `json:"candidatesTokenCount"`
		Total    int32 `json:"totalTokenCount"`
		Cached   int32 `json:"cachedContentTokenCount"`
		Thinking int32 `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Error *geminiError `json:"error"`
}

type geminiOutput struct {
	id      string
	thought bool
	signed  bool
	text    strings.Builder
	parts   []geminiPart
}

func readGeminiStream(ctx context.Context, response *http.Response, model *commonv1.ModelRef, timer *time.Timer, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), maxSSEEventBytes)
	var frame strings.Builder
	var outputs []*geminiOutput
	var usage *commonv1.TokenUsage
	var finish commonv1.FinishReason
	hasOutput := false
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
		// 即使超时回调尚未取消请求，也不接收迟到的事件。
		if !timer.Stop() {
			return modelFailure(commonv1.ModelErrorCode_MODEL_TIMEOUT, hasOutput), nil
		}
		var chunk geminiChunk
		if err := json.Unmarshal([]byte(frame.String()), &chunk); err != nil {
			return transportFailure(ctx, err, hasOutput), nil
		}
		frame.Reset()
		timer.Reset(modelIdleTimeout)
		if chunk.Error != nil {
			return geminiFailure(0, *chunk.Error, response.Header, hasOutput), nil
		}
		if block := chunk.PromptFeedback.BlockReason; block != "" && block != "BLOCK_REASON_UNSPECIFIED" {
			finish = commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER
		}
		if value := chunk.Usage; value != nil {
			usage = &commonv1.TokenUsage{
				InputTokens: value.Input, OutputTokens: value.Output, TotalTokens: value.Total,
				CachedInputTokens: value.Cached, ThinkingTokens: value.Thinking,
			}
		}
		for _, candidate := range chunk.Candidates {
			if candidate.Index != 0 {
				continue
			}
			if reason := candidate.FinishReason; reason != "" && reason != "FINISH_REASON_UNSPECIFIED" {
				finish = geminiFinishReason(reason)
			}
			for _, part := range candidate.Content.Parts {
				if part.Text == nil && part.Signature == "" {
					continue
				}
				if len(outputs) == 0 || outputs[len(outputs)-1].thought != part.Thought {
					id, err := uuid.NewV7()
					if err != nil {
						return nil, err
					}
					output := &geminiOutput{id: id.String(), thought: part.Thought}
					outputs = append(outputs, output)
					if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: output.item(model, "")}}); err != nil {
						return nil, err
					}
				}
				output := outputs[len(outputs)-1]
				output.parts = append(output.parts, part)
				output.signed = output.signed || part.Signature != ""
				if part.Text == nil || *part.Text == "" {
					continue
				}
				hasOutput = true
				output.text.WriteString(*part.Text)
				delta := &commonv1.ItemDelta{ItemId: output.id}
				if part.Thought {
					delta.Thinking = *part.Text
				} else {
					delta.Text = *part.Text
				}
				if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemDelta{ItemDelta: delta}}); err != nil {
					return nil, err
				}
			}
		}
	}
	if !timer.Stop() {
		return modelFailure(commonv1.ModelErrorCode_MODEL_TIMEOUT, hasOutput), nil
	}
	if err := scanner.Err(); err != nil || ctx.Err() != nil || frame.Len() != 0 || finish == commonv1.FinishReason_FINISH_REASON_UNSPECIFIED {
		return transportFailure(ctx, err, hasOutput), nil
	}
	// Gemini 没有 [DONE]。确认结束原因及正常 EOF 后才提交条目，避免把半轮签名写入可回放历史。
	return completeGemini(outputs, model, finish, usage, send)
}

func (o *geminiOutput) item(model *commonv1.ModelRef, text string) *commonv1.ConversationItem {
	if !o.thought {
		return assistantItem(o.id, model, text)
	}
	return &commonv1.ConversationItem{Id: o.id, Model: model, Content: &commonv1.ConversationItem_Thinking{
		Thinking: &commonv1.ThinkingItem{Text: text},
	}}
}

func completeGemini(outputs []*geminiOutput, model *commonv1.ModelRef, finish commonv1.FinishReason, usage *commonv1.TokenUsage, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	var incomplete commonv1.IncompleteReason
	switch finish {
	case commonv1.FinishReason_FINISH_REASON_LENGTH:
		incomplete = commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT
	case commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER:
		incomplete = commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER
	}
	for _, output := range outputs {
		item := output.item(model, output.text.String())
		item.Status = commonv1.ItemStatus_ITEM_STATUS_COMPLETED
		if incomplete != commonv1.IncompleteReason_INCOMPLETE_REASON_UNSPECIFIED {
			item.Status, item.IncompleteReason = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE, incomplete
		} else if output.signed {
			// 签名属于具体的 Part，回放时保留各 Part 的边界、顺序和签名原值。
			data, err := json.Marshal(output.parts)
			if err != nil {
				return nil, err
			}
			item.ProviderData = &commonv1.ProviderData{Model: model, Data: data}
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
	return &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED, FinishReason: finish}, nil
}

func geminiFinishReason(reason string) commonv1.FinishReason {
	switch reason {
	case "STOP":
		return commonv1.FinishReason_FINISH_REASON_STOP
	case "MAX_TOKENS":
		return commonv1.FinishReason_FINISH_REASON_LENGTH
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT",
		"IMAGE_RECITATION", "MODEL_ARMOR":
		return commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS":
		return commonv1.FinishReason_FINISH_REASON_TOOL_CALLS
	default:
		return commonv1.FinishReason_FINISH_REASON_OTHER
	}
}

type geminiError struct {
	Code    int    `json:"code"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Details []struct {
		Reason string `json:"reason"`
	} `json:"details"`
}

func classifyGeminiResponse(response *http.Response) *commonv1.RunFinished {
	var body struct {
		Error geminiError `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(response.Body, 64<<10)).Decode(&body)
	return geminiFailure(response.StatusCode, body.Error, response.Header, false)
}

func geminiFailure(status int, upstream geminiError, headers http.Header, hasOutput bool) *commonv1.RunFinished {
	if status == 0 {
		status = upstream.Code
	}
	code := classifyUpstream(status, upstreamError{})
	switch upstream.Status {
	case "UNAUTHENTICATED", "PERMISSION_DENIED":
		code = commonv1.ModelErrorCode_MODEL_AUTH_FAILED
	case "RESOURCE_EXHAUSTED":
		code = commonv1.ModelErrorCode_MODEL_RATE_LIMITED
	case "NOT_FOUND":
		code = commonv1.ModelErrorCode_MODEL_NOT_FOUND
	case "DEADLINE_EXCEEDED":
		code = commonv1.ModelErrorCode_MODEL_TIMEOUT
	case "INTERNAL", "UNAVAILABLE":
		code = commonv1.ModelErrorCode_MODEL_SERVER_ERROR
	}
	for _, detail := range upstream.Details {
		switch detail.Reason {
		case "API_KEY_INVALID", "API_KEY_SERVICE_BLOCKED", "API_KEY_EXPIRED":
			code = commonv1.ModelErrorCode_MODEL_AUTH_FAILED
		case "CONTEXT_LENGTH_EXCEEDED", "CONTEXT_WINDOW_EXCEEDED":
			code = commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW
		case "RESOURCE_QUOTA_EXCEEDED":
			code = commonv1.ModelErrorCode_MODEL_QUOTA_EXCEEDED
		}
	}
	// Gemini 的超长错误也会用通用的 INVALID_ARGUMENT 或 INTERNAL，只在明确的输入限制语句中识别。
	if code == commonv1.ModelErrorCode_MODEL_INVALID_REQUEST || code == commonv1.ModelErrorCode_MODEL_SERVER_ERROR {
		message := strings.ToLower(upstream.Message)
		if strings.Contains(message, "input token count") && strings.Contains(message, "exceeds the maximum number of tokens allowed") {
			code = commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW
		}
	}
	finished := modelFailure(code, hasOutput)
	if finished.GetError().GetRetryable() {
		finished.Error.RetryAfterMs = retryAfter(headers.Get("Retry-After"), time.Now())
	}
	return finished
}
