package llmapi

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/google/uuid"
)

type geminiChunk struct {
	Candidates []struct {
		Index   int `json:"index"`
		Content struct {
			Parts []struct {
				geminiTextPart
				Call *geminiFunctionCall `json:"functionCall"`
			} `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	Usage *struct {
		Input      int32 `json:"promptTokenCount"`
		Candidates int32 `json:"candidatesTokenCount"`
		Total      int32 `json:"totalTokenCount"`
		Cached     int32 `json:"cachedContentTokenCount"`
		Thinking   int32 `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
	Error *geminiError `json:"error"`
}

type geminiOutput struct {
	tool    *streamedTool
	id      string
	thought bool
	signed  bool
	text    strings.Builder
	parts   []geminiTextPart
}

func readGeminiStream(ctx context.Context, response *http.Response, model *commonv1.ModelRef, timer *time.Timer, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), maxSSEEventBytes)
	var frame strings.Builder
	var outputs []*geminiOutput
	calls := make(map[string]*streamedTool)
	var usage *commonv1.TokenUsage
	var finishReason string
	hasOutput := false
	for scanner.Scan() {
		line := scanner.Text()
		if field, value, ok := strings.Cut(line, ":"); ok && field == "data" {
			if frame.Len()+len(value)+1 > maxSSEEventBytes {
				return transportFailure(ctx, nil, hasOutput), nil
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
			finishReason = "SAFETY"
		}
		if value := chunk.Usage; value != nil {
			usage = &commonv1.TokenUsage{
				InputTokens: value.Input, OutputTokens: value.Candidates + value.Thinking, TotalTokens: value.Total,
				CachedInputTokens: value.Cached, ThinkingTokens: value.Thinking,
			}
		}
		for _, candidate := range chunk.Candidates {
			if candidate.Index != 0 {
				continue
			}
			if reason := candidate.FinishReason; reason != "" && reason != "FINISH_REASON_UNSPECIFIED" {
				finishReason = reason
			}
			for _, part := range candidate.Content.Parts {
				if call := part.Call; call != nil {
					tool := calls[call.ID]
					if tool == nil {
						if call.Name == "" {
							return transportFailure(ctx, nil, hasOutput), nil
						}
						tool = &streamedTool{model: model, name: call.Name, replay: toolReplay{ToolCallID: call.ID}}
						outputs = append(outputs, &geminiOutput{tool: tool})
						if call.ID != "" {
							calls[call.ID] = tool
						}
					}
					if part.Signature != "" {
						tool.replay.Signature = part.Signature
					}
					// 原生 args 是一个对象。兼容服务也可能按调用 ID 发送字符串分片。
					raw := string(call.Args)
					if strings.HasPrefix(raw, "\"") {
						if err := json.Unmarshal(call.Args, &raw); err != nil {
							return transportFailure(ctx, err, hasOutput), nil
						}
					}
					if err := tool.appendArguments(raw, send); err != nil {
						return nil, err
					}
					hasOutput = true
					continue
				}
				if part.Text == nil && part.Signature == "" {
					continue
				}
				if len(outputs) == 0 || outputs[len(outputs)-1].tool != nil || outputs[len(outputs)-1].thought != part.Thought {
					id, err := uuid.NewV7()
					if err != nil {
						return nil, err
					}
					output := &geminiOutput{id: id.String(), thought: part.Thought}
					outputs = append(outputs, output)
					item := output.item(model, "")
					// models 在条目开始时为专有数据标记来源，供停止快照保留。
					item.ProviderData = &commonv1.ProviderData{}
					if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: item}}); err != nil {
						return nil, err
					}
				}
				output := outputs[len(outputs)-1]
				output.parts = append(output.parts, part.geminiTextPart)
				output.signed = output.signed || part.Signature != ""
				data, err := json.Marshal(part.geminiTextPart)
				if err != nil {
					return nil, err
				}
				var content string
				if part.Text != nil {
					content = *part.Text
				}
				hasOutput = hasOutput || content != "" || part.Signature != ""
				output.text.WriteString(content)
				delta := &commonv1.ItemDelta{ItemId: output.id, ProviderDataDelta: append(data, '\n')}
				if part.Thought {
					delta.Thinking = content
				} else {
					delta.Text = content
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
	if err := scanner.Err(); err != nil || ctx.Err() != nil || frame.Len() != 0 || finishReason == "" {
		return transportFailure(ctx, err, hasOutput), nil
	}
	// Gemini 没有 [DONE]。确认结束原因及正常 EOF 后才提交条目，避免把半轮签名写入可回放历史。
	return completeGemini(outputs, model, geminiFinished(finishReason, hasOutput), usage, send)
}

func (o *geminiOutput) item(model *commonv1.ModelRef, text string) *commonv1.ConversationItem {
	if !o.thought {
		return assistantItem(o.id, model, text)
	}
	return thinkingItem(o.id, model, text)
}

func completeGemini(outputs []*geminiOutput, model *commonv1.ModelRef, finished *commonv1.RunFinished, usage *commonv1.TokenUsage, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	if finished.GetError().GetRetryable() {
		// 保持条目未结束，由会话在重试时作废，或在最终失败时保存为未完成。
		outputs = nil
	}
	var incomplete commonv1.IncompleteReason
	switch finished.GetFinishReason() {
	case commonv1.FinishReason_FINISH_REASON_LENGTH:
		incomplete = commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT
	case commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER:
		incomplete = commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER
	default:
		if finished.GetError() != nil {
			incomplete = commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR
		}
	}
	for _, output := range outputs {
		if tool := output.tool; tool != nil {
			if finished.GetError() != nil {
				continue
			}
			if finished.FinishReason == commonv1.FinishReason_FINISH_REASON_STOP {
				finished.FinishReason = commonv1.FinishReason_FINISH_REASON_TOOL_CALLS
			}
			if tool.arguments.Len() == 0 {
				if err := tool.appendArguments("{}", send); err != nil {
					return nil, err
				}
			}
			if err := tool.complete(finished.FinishReason, send); err != nil {
				return nil, err
			}
			continue
		}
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
	return finished, nil
}

func geminiFinished(reason string, hasOutput bool) *commonv1.RunFinished {
	finish := commonv1.FinishReason_FINISH_REASON_OTHER
	var code commonv1.ModelErrorCode
	switch reason {
	case "STOP":
		finish = commonv1.FinishReason_FINISH_REASON_STOP
	case "MAX_TOKENS", "CONTINUATION":
		// 两者均已达到生成上限，保留截断内容。是否继续由用户决定。
		finish = commonv1.FinishReason_FINISH_REASON_LENGTH
	case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT",
		"IMAGE_RECITATION", "MODEL_ARMOR", "ESCALATION", "PUP_LIMITED_DISABLED":
		finish = commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER
		code = commonv1.ModelErrorCode_MODEL_INVALID_REQUEST
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS":
		finish = commonv1.FinishReason_FINISH_REASON_TOOL_CALLS
		code = commonv1.ModelErrorCode_MODEL_INVALID_REQUEST
	case "MISSING_THOUGHT_SIGNATURE":
		code = commonv1.ModelErrorCode_MODEL_INVALID_REQUEST
	default:
		// MALFORMED_RESPONSE、OTHER 等没有给出可确认完成的回答。
		code = commonv1.ModelErrorCode_MODEL_SERVER_ERROR
	}
	if code == commonv1.ModelErrorCode_MODEL_ERROR_CODE_UNSPECIFIED {
		return &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED, FinishReason: finish}
	}
	failed := modelFailure(code, hasOutput)
	failed.FinishReason = finish
	switch {
	case reason == "MISSING_THOUGHT_SIGNATURE":
		failed.Error.Message = "模型服务要求补充思考签名，请尝试新建会话"
	case reason == "PUP_LIMITED_DISABLED":
		failed.Error.Message = "模型服务限制或停用了当前账号，请检查账号状态"
	case finish == commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER:
		failed.Error.Message = "模型服务拦截了本次内容，请调整提问后重试"
	}
	return failed
}

type geminiError struct {
	Code    int    `json:"code"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Details []struct {
		Reason string `json:"reason"`
	} `json:"details"`
}

func classifyGeminiResponse(ctx context.Context, response *http.Response) *commonv1.RunFinished {
	const maxErrorBytes = 64 << 10
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxErrorBytes+1))
	if err != nil || ctx.Err() != nil {
		return transportFailure(ctx, err, false)
	}
	var body struct {
		Error geminiError `json:"error"`
	}
	if len(payload) > maxErrorBytes || json.Unmarshal(payload, &body) != nil {
		return geminiFailure(response.StatusCode, geminiError{}, response.Header, false)
	}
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
