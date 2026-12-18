package llmapi

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

const (
	minResponsesOutputTokens = 16
	// 完成事件包含完整输出和密文，单个事件可能比文本增量大得多。
	maxResponsesEventBytes = 8 << 20
)

type responsesRequest struct {
	Tools           []any               `json:"tools,omitempty"`
	ToolChoice      any                 `json:"tool_choice,omitempty"`
	Model           string              `json:"model"`
	Input           []any               `json:"input"`
	Instructions    string              `json:"instructions,omitempty"`
	Stream          bool                `json:"stream"`
	Store           bool                `json:"store"`
	Include         []string            `json:"include"`
	MaxOutputTokens int32               `json:"max_output_tokens,omitempty"`
	Reasoning       *responsesReasoning `json:"reasoning,omitempty"`
}

type responsesReasoning struct {
	Effort  string `json:"effort,omitempty"`
	Summary string `json:"summary,omitempty"`
}

type responsesInputMessage struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

type responsesPart struct {
	Type    string `json:"type"`
	Text    string `json:"text"`
	Refusal string `json:"refusal,omitempty"`
}

type responsesReasoningItem struct {
	Type             string          `json:"type"`
	ID               string          `json:"id"`
	Summary          []responsesPart `json:"summary"`
	EncryptedContent string          `json:"encrypted_content"`
}

type responsesOutputItem struct {
	CallID    string  `json:"call_id"`
	Name      string  `json:"name"`
	Arguments *string `json:"arguments"`
	responsesReasoningItem
	Status  string          `json:"status"`
	Content []responsesPart `json:"content"`
}

type responsesEvent struct {
	OutputIndex  int                  `json:"output_index"`
	Arguments    *string              `json:"arguments"`
	Type         string               `json:"type"`
	Code         string               `json:"code"`
	Item         *responsesOutputItem `json:"item"`
	ItemID       string               `json:"item_id"`
	Delta        string               `json:"delta"`
	SummaryIndex int                  `json:"summary_index"`
	Response     *struct {
		Error             upstreamError `json:"error"`
		IncompleteDetails struct {
			Reason string `json:"reason"`
		} `json:"incomplete_details"`
		Usage *struct {
			InputTokens       int32 `json:"input_tokens"`
			OutputTokens      int32 `json:"output_tokens"`
			TotalTokens       int32 `json:"total_tokens"`
			InputTokenDetails struct {
				CachedTokens int32 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
			OutputTokenDetails struct {
				ReasoningTokens int32 `json:"reasoning_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	} `json:"response"`
}

func (h *handler) chatResponses(ctx context.Context, request chatInput, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	provider, chat, model := request.GetProvider(), request.GetChat(), request.GetModel()
	payload := responsesRequest{
		Model: chat.GetModel().GetModelId(), Input: make([]any, 0, len(chat.GetItems())),
		Instructions: chat.GetSystemPrompt(), Stream: true, Store: false, Include: []string{"reasoning.encrypted_content"},
	}
	if supportsLimit := model.GetCompatibility().GetFields()["supportsMaxOutputTokens"]; supportsLimit == nil || supportsLimit.GetBoolValue() {
		payload.MaxOutputTokens = chat.GetMaxOutputTokens()
		if payload.MaxOutputTokens != 0 && payload.MaxOutputTokens < minResponsesOutputTokens {
			failure := modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false)
			failure.Error.Message = "Responses 的输出上限至少为 16 token，请检查模型配置"
			return failure, nil
		}
	} else if chat.GetPurpose() == modelsv1.ChatPurpose_CHAT_PURPOSE_TITLE {
		failure := modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false)
		failure.Error.Message = "该模型服务禁用了输出上限，无法生成标题"
		return failure, nil
	}
	if effort := chat.GetThinkingLevel(); effort != "" || len(model.GetCapabilities().GetThinkingLevels()) > 0 {
		payload.Reasoning = &responsesReasoning{Effort: effort}
		if effort != "none" {
			payload.Reasoning.Summary = "auto"
		}
	}
	payload.Tools, payload.ToolChoice = openAITools(request, false)
	toolIDs := make(map[string]string)
	var pendingReasoning []any
	for _, item := range chat.GetItems() {
		switch {
		case item.GetToolCall() != nil:
			call := item.GetToolCall()
			replay := replayTool(item, chat.GetModel())
			id := replay.callID(call)
			toolIDs[call.GetCallId()] = id
			entry := map[string]string{"type": "function_call", "call_id": id, "name": call.GetName(), "arguments": toolArguments(call)}
			// 仅在本次回放了配对推理时携带上游条目 ID，否则只用 call_id 关联工具结果。
			if len(pendingReasoning) > 0 && item.GetStatus() == commonv1.ItemStatus_ITEM_STATUS_COMPLETED && proto.Equal(item.GetModel(), chat.GetModel()) {
				payload.Input = append(payload.Input, pendingReasoning...)
				if replay.ItemID != "" {
					entry["id"] = replay.ItemID
				}
			}
			pendingReasoning = pendingReasoning[:0]
			payload.Input = append(payload.Input, entry)
		case item.GetToolResult() != nil:
			result := item.GetToolResult()
			text, err := openAIContent(result.GetContent(), request.images, true)
			if err != nil {
				return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
			}
			id := toolIDs[result.GetCallId()]
			if id == "" {
				id = result.GetCallId()
			}
			payload.Input = append(payload.Input, map[string]any{"type": "function_call_output", "call_id": id, "output": text})
		case item.GetThinking() != nil:
			// models 已按服务、模型和服务修订号过滤来源。此处只识别 Responses 的推理条目。
			if item.GetStatus() != commonv1.ItemStatus_ITEM_STATUS_COMPLETED {
				continue
			}
			var reasoning responsesReasoningItem
			if data := item.GetProviderData().GetData(); len(data) != 0 &&
				json.Unmarshal(data, &reasoning) == nil && reasoning.Type == "reasoning" &&
				reasoning.ID != "" && reasoning.Summary != nil && reasoning.EncryptedContent != "" {
				pendingReasoning = append(pendingReasoning, reasoning)
			}
		case item.GetMessage() != nil:
			message := item.GetMessage()
			var role string
			switch message.GetRole() {
			case commonv1.MessageRole_MESSAGE_ROLE_USER:
				role = "user"
			case commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT:
				role = "assistant"
			default:
				return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
			}
			content, err := openAIContent(message.GetContent(), request.images, true)
			if err != nil {
				return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
			}
			text, _ := content.(string)
			// 只和本轮由上游确认结束的同源回答一起回放推理。
			reason := item.GetIncompleteReason()
			answerEnded := item.GetStatus() == commonv1.ItemStatus_ITEM_STATUS_COMPLETED ||
				reason == commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT ||
				reason == commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER
			if role == "assistant" && answerEnded && strings.TrimSpace(text) != "" &&
				proto.Equal(item.GetModel(), chat.GetModel()) {
				payload.Input = append(payload.Input, pendingReasoning...)
			}
			pendingReasoning = pendingReasoning[:0]
			if role == "assistant" && content == "" {
				continue
			}
			payload.Input = append(payload.Input, responsesInputMessage{Role: role, Content: content})
		default:
			return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("编码 Responses 请求: %w", err)
	}
	requestCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost,
		provider.GetConfig().GetBaseUrl()+"/responses", bytes.NewReader(body))
	if err != nil {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	setProviderHeaders(req, provider)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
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
	if response.StatusCode != http.StatusOK {
		return classifyResponse(response), nil
	}
	if mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type")); err != nil || mediaType != "text/event-stream" {
		return modelFailure(commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR, false), nil
	}
	finished, err := readResponsesStream(requestCtx, response.Body, chat.GetModel(), timer, send)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return finished, err
}

type responsesPendingItem struct {
	tool          *streamedTool
	argumentsDone bool
	id            string
	kind          string
	summaryIndex  int
}

func readResponsesStream(ctx context.Context, body io.Reader, model *commonv1.ModelRef, timer *time.Timer, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxResponsesEventBytes)
	pending := make(map[string]*responsesPendingItem)
	var incomplete []*commonv1.ConversationItem
	var tools []*streamedTool
	var incompleteTool bool
	var frame strings.Builder
	hasOutput, hasVisibleAnswer := false, false
stream:
	for scanner.Scan() {
		line := scanner.Text()
		if field, value, ok := strings.Cut(line, ":"); ok && field == "data" {
			if frame.Len()+len(value)+1 > maxResponsesEventBytes {
				break
			}
			frame.WriteString(strings.TrimPrefix(value, " "))
			frame.WriteByte('\n')
		}
		if line != "" || frame.Len() == 0 {
			continue
		}
		var event responsesEvent
		if err := json.Unmarshal([]byte(frame.String()), &event); err != nil || event.Type == "" {
			break
		}
		frame.Reset()
		// 心跳注释和未收全的事件不延长空闲时限。
		timer.Reset(modelIdleTimeout)
		switch event.Type {
		case "response.output_item.added":
			item := event.Item
			if item == nil || item.ID == "" || pending[item.ID] != nil {
				break stream
			}
			if item.Type == "function_call" {
				if item.CallID == "" || item.Name == "" {
					break stream
				}
				tool := &streamedTool{model: model, index: event.OutputIndex, name: item.Name, replay: toolReplay{ItemID: item.ID, ToolCallID: item.CallID}}
				var initial string
				if item.Arguments != nil {
					initial = *item.Arguments
				}
				if err := tool.appendArguments(initial, send); err != nil {
					return nil, err
				}
				pending[item.ID] = &responsesPendingItem{kind: item.Type, tool: tool}
				tools = append(tools, tool)
				hasOutput = true
				continue
			}
			if item.Type != "message" && item.Type != "reasoning" {
				continue
			}
			id, err := uuid.NewV7()
			if err != nil {
				return nil, fmt.Errorf("生成 Responses 条目 ID: %w", err)
			}
			pending[item.ID] = &responsesPendingItem{id: id.String(), kind: item.Type}
			started := responsesItem(id.String(), model, item.Type, "")
			if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: started}}); err != nil {
				return nil, err
			}
		case "response.function_call_arguments.delta", "response.function_call_arguments.done":
			started := pending[event.ItemID]
			if started == nil || started.tool == nil {
				break stream
			}
			delta := event.Delta
			if event.Type == "response.function_call_arguments.done" {
				var valid bool
				delta, valid = started.argumentSuffix(event.Arguments)
				if !valid {
					break stream
				}
				started.argumentsDone = started.argumentsDone || event.Arguments != nil
			} else if started.argumentsDone {
				break stream
			}
			if err := started.tool.appendArguments(delta, send); err != nil {
				return nil, err
			}
		case "response.output_text.delta", "response.refusal.delta", "response.reasoning_summary_text.delta":
			item := pending[event.ItemID]
			isSummary := event.Type == "response.reasoning_summary_text.delta"
			if item == nil || item.tool != nil || (item.kind == "reasoning") != isSummary {
				break stream
			}
			if event.Delta == "" {
				continue
			}
			delta := &commonv1.ItemDelta{ItemId: item.id}
			if isSummary {
				delta.Thinking = event.Delta
				if event.SummaryIndex > item.summaryIndex {
					delta.Thinking = "\n\n" + delta.Thinking
				}
				item.summaryIndex = event.SummaryIndex
			} else {
				delta.Text = event.Delta
			}
			hasOutput = true
			if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemDelta{ItemDelta: delta}}); err != nil {
				return nil, err
			}
		case "response.output_item.done":
			item := event.Item
			if item == nil {
				break stream
			}
			if item.Type != "function_call" && item.Type != "message" && item.Type != "reasoning" {
				continue
			}
			started := pending[item.ID]
			if started == nil || item.Type != started.kind {
				break stream
			}
			delete(pending, item.ID)
			if started.tool != nil {
				suffix, valid := started.argumentSuffix(item.Arguments)
				if !valid {
					break stream
				}
				if err := started.tool.appendArguments(suffix, send); err != nil {
					return nil, err
				}
				if item.Status == "incomplete" {
					incompleteTool = true
				}
				continue
			}
			completed, text, err := completeResponsesItem(started.id, model, item)
			if err != nil {
				return nil, err
			}
			hasOutput = hasOutput || text != "" || completed.GetProviderData() != nil
			hasVisibleAnswer = hasVisibleAnswer || (item.Type == "message" && strings.TrimSpace(text) != "")
			if item.Status == "incomplete" {
				incomplete = append(incomplete, completed)
				continue
			}
			if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: completed}}); err != nil {
				return nil, err
			}
		case "error":
			return modelFailure(classifyUpstream(0, upstreamError{Code: event.Code}), hasOutput), nil
		case "response.completed", "response.incomplete", "response.failed":
			response := event.Response
			if response == nil {
				break stream
			}
			if event.Type == "response.failed" {
				code := commonv1.ModelErrorCode_MODEL_SERVER_ERROR
				if response.Error.Code != "" || response.Error.Type != "" {
					code = classifyUpstream(0, response.Error)
				}
				return modelFailure(code, hasOutput), nil
			}
			if len(pending) != 0 || (event.Type == "response.completed" && (incompleteTool || len(incomplete) != 0)) {
				break stream
			}
			finish := commonv1.FinishReason_FINISH_REASON_STOP
			slices.SortStableFunc(tools, func(a, b *streamedTool) int { return cmp.Compare(a.index, b.index) })
			if event.Type == "response.incomplete" {
				finish = commonv1.FinishReason_FINISH_REASON_OTHER
				reason := commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR
				switch response.IncompleteDetails.Reason {
				case "max_output_tokens":
					finish = commonv1.FinishReason_FINISH_REASON_LENGTH
					reason = commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT
				case "content_filter":
					finish = commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER
					reason = commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER
				}
				for _, tool := range tools {
					incomplete = append(incomplete, tool.item())
				}
				for _, item := range incomplete {
					item.Status, item.IncompleteReason = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE, reason
					if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}}); err != nil {
						return nil, err
					}
				}
			}
			if len(tools) > 0 && event.Type == "response.completed" {
				finish = commonv1.FinishReason_FINISH_REASON_TOOL_CALLS

				for _, tool := range tools {
					if err := tool.complete(finish, send); err != nil {
						return nil, err
					}
				}
			}
			if usage := response.Usage; usage != nil {
				if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_Usage{Usage: &commonv1.TokenUsage{
					InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens, TotalTokens: usage.TotalTokens,
					CachedInputTokens: usage.InputTokenDetails.CachedTokens, ThinkingTokens: usage.OutputTokenDetails.ReasoningTokens,
				}}}); err != nil {
					return nil, err
				}
			}
			if finish == commonv1.FinishReason_FINISH_REASON_LENGTH && !hasVisibleAnswer {
				failure := modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, hasOutput)
				failure.FinishReason = finish
				failure.Error.Message = "模型已用完输出预算，未生成可见回答。请提高输出上限或降低思考档位后重试。"
				return failure, nil
			}
			return &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED, FinishReason: finish}, nil
		}
	}
	return transportFailure(ctx, scanner.Err(), hasOutput), nil
}

// 完成帧可省略参数或补齐尚未发出的后缀，不能改写已发增量或先前确认的完整参数。
func (item *responsesPendingItem) argumentSuffix(full *string) (string, bool) {
	if full == nil {
		return "", true
	}
	suffix, ok := strings.CutPrefix(*full, item.tool.arguments.String())
	return suffix, ok && (!item.argumentsDone || suffix == "")
}

func responsesItem(id string, model *commonv1.ModelRef, kind, text string) *commonv1.ConversationItem {
	if kind == "message" {
		return assistantItem(id, model, text)
	}
	return &commonv1.ConversationItem{Id: id, Model: model,
		Content: &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: text}},
	}
}

func completeResponsesItem(id string, model *commonv1.ModelRef, item *responsesOutputItem) (*commonv1.ConversationItem, string, error) {
	var text strings.Builder
	if item.Type == "reasoning" {
		for _, part := range item.Summary {
			if part.Type == "summary_text" && part.Text != "" {
				if text.Len() != 0 {
					text.WriteString("\n\n")
				}
				text.WriteString(part.Text)
			}
		}
	} else {
		for _, part := range item.Content {
			switch part.Type {
			case "output_text":
				text.WriteString(part.Text)
			case "refusal":
				text.WriteString(part.Refusal)
			}
		}
	}
	result := responsesItem(id, model, item.Type, text.String())
	result.Status = commonv1.ItemStatus_ITEM_STATUS_COMPLETED
	if item.Type == "reasoning" && item.EncryptedContent != "" {
		reasoning := item.responsesReasoningItem
		if reasoning.Summary == nil {
			reasoning.Summary = []responsesPart{}
		}
		data, err := json.Marshal(reasoning)
		if err != nil {
			return nil, "", fmt.Errorf("编码 Responses 推理条目: %w", err)
		}
		result.ProviderData = &commonv1.ProviderData{Model: model, Data: data}
	}
	return result, text.String(), nil
}
