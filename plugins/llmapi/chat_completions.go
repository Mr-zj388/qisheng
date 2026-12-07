package llmapi

import (
	"bufio"
	"bytes"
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
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	modelIdleTimeout = 300 * time.Second
	maxSSEEventBytes = 1 << 20
)

type chatChunk struct {
	Choices []struct {
		Index        int        `json:"index"`
		Delta        chatDelta  `json:"delta"`
		FinishReason string     `json:"finish_reason"`
		Usage        *chatUsage `json:"usage"`
	} `json:"choices"`
	Usage *chatUsage     `json:"usage"`
	Error *upstreamError `json:"error"`
}

type chatDelta struct {
	Content          string            `json:"content"`
	ReasoningContent string            `json:"reasoning_content"`
	Reasoning        string            `json:"reasoning"`
	ReasoningText    string            `json:"reasoning_text"`
	ReasoningDetails []json.RawMessage `json:"reasoning_details"`
	ReasoningOpaque  json.RawMessage   `json:"reasoning_opaque"`
	ExtraContent     json.RawMessage   `json:"extra_content"`
	ToolCalls        []chatToolDelta   `json:"tool_calls"`
}

type chatToolDelta struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
	ExtraContent json.RawMessage `json:"extra_content"`
}

type chatUsage struct {
	Input   int32 `json:"prompt_tokens"`
	Output  int32 `json:"completion_tokens"`
	Total   int32 `json:"total_tokens"`
	Details struct {
		Reasoning int32 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (h *handler) chatCompletions(ctx context.Context, request *modelsv1.ProviderChatRequest, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	provider, chat := request.GetProvider(), request.GetChat()
	if provider.GetConfig().GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	model := request.GetModel()
	compat := chatCompat(model)
	reasoningModel := len(model.GetCapabilities().GetThinkingLevels()) > 0
	messages, err := chatMessages(chat, reasoningModel, compat)
	if err != nil {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	params := map[string]any{"model": chat.GetModel().GetModelId(), "messages": messages, "stream": true}
	if maxTokens := chat.GetMaxOutputTokens(); maxTokens != 0 {
		params[compat.maxTokensField] = maxTokens
	}
	if compat.usageInStreaming {
		params["stream_options"] = map[string]bool{"include_usage": true}
	}
	level := chat.GetThinkingLevel()
	if level == "" && !reasoningModel && model.GetCapabilityOverrides().GetThinking() != nil {
		baseLevels := model.GetBaseCapabilities().GetThinkingLevels()
		if slices.Contains(baseLevels, "none") || slices.Contains(baseLevels, "off") {
			level = "none"
		}
		switch compat.thinkingFormat {
		case "deepseek", "ant-ling", "zai", "qwen", "qwen-chat-template", "together", "string-thinking":
			level = "none"
		}
	}
	compat.addThinking(params, level)
	body, err := json.Marshal(params)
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
	return readChatStream(requestCtx, response.Body, chat.GetModel(), timer, compat.finishReason, send)
}

func readChatStream(ctx context.Context, body io.Reader, model *commonv1.ModelRef, timer *time.Timer, needsFinishReason bool, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxSSEEventBytes)
	output := chatOutput{model: model, send: send}
	var frame strings.Builder
	for scanner.Scan() {
		line := scanner.Text()
		if field, value, ok := strings.Cut(line, ":"); ok && field == "data" {
			if frame.Len()+len(value)+1 > maxSSEEventBytes {
				return transportFailure(ctx, nil, output.hasOutput()), nil
			}
			frame.WriteString(strings.TrimPrefix(value, " "))
			frame.WriteByte('\n')
		}
		if line != "" || frame.Len() == 0 {
			continue
		}
		data := strings.TrimSuffix(frame.String(), "\n")
		frame.Reset()
		// Stop 失败表示本轮计时已到期。即使回调尚未取消请求，也不接受迟到的数据。
		if !timer.Stop() {
			return modelFailure(commonv1.ModelErrorCode_MODEL_TIMEOUT, output.hasOutput()), nil
		}
		if data == "[DONE]" {
			return output.complete(ctx, needsFinishReason)
		}
		var chunk chatChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return transportFailure(ctx, err, output.hasOutput()), nil
		}
		// 心跳注释和零散字节都不算模型数据。
		timer.Reset(modelIdleTimeout)
		if chunk.Error != nil {
			return modelFailure(classifyUpstream(0, *chunk.Error), output.hasOutput()), nil
		}
		if err := output.add(chunk); err != nil {
			return nil, err
		}
	}
	if scanner.Err() == nil && ctx.Err() == nil && frame.Len() == 0 &&
		(output.failed || (output.finish != commonv1.FinishReason_FINISH_REASON_UNSPECIFIED && output.finish != commonv1.FinishReason_FINISH_REASON_OTHER)) {
		return output.complete(ctx, needsFinishReason)
	}
	return transportFailure(ctx, scanner.Err(), output.hasOutput()), nil
}

type chatOutput struct {
	model            *commonv1.ModelRef
	send             func(*commonv1.RunEvent) error
	answer, thinking streamedChatText
	replay           chatReasoningReplay
	tools            map[int]*streamedChatTool
	finish           commonv1.FinishReason
	usage            *chatUsage
	failed           bool
}

type streamedChatText struct {
	id   string
	text strings.Builder
}

type streamedChatTool struct {
	id, name  string
	arguments strings.Builder
	signature json.RawMessage
}

func (output *chatOutput) hasOutput() bool {
	return output.answer.id != "" || output.thinking.id != "" || len(output.tools) > 0
}

func (output *chatOutput) add(chunk chatChunk) error {
	if chunk.Usage != nil {
		output.usage = chunk.Usage
	}
	for _, choice := range chunk.Choices {
		if choice.Index != 0 {
			continue
		}
		if chunk.Usage == nil && choice.Usage != nil {
			output.usage = choice.Usage
		}
		if choice.FinishReason != "" {
			output.finish = finishReason(choice.FinishReason)
			output.failed = choice.FinishReason == "error"
		}
		if err := output.addDelta(choice.Delta); err != nil {
			return err
		}
	}
	return nil
}

func (output *chatOutput) addDelta(delta chatDelta) error {
	if err := output.addThinking(delta); err != nil {
		return err
	}
	if delta.Content != "" {
		if err := output.appendText(&output.answer, &commonv1.ItemDelta{Text: delta.Content}); err != nil {
			return err
		}
	}
	for _, deltaTool := range delta.ToolCalls {
		if output.tools == nil {
			output.tools = make(map[int]*streamedChatTool)
		}
		tool := output.tools[deltaTool.Index]
		if tool == nil {
			tool = &streamedChatTool{}
			output.tools[deltaTool.Index] = tool
		}
		if deltaTool.ID != "" {
			tool.id = deltaTool.ID
		}
		if deltaTool.Function.Name != "" {
			tool.name = deltaTool.Function.Name
		}
		tool.arguments.WriteString(deltaTool.Function.Arguments)
		if presentJSON(deltaTool.ExtraContent) {
			tool.signature = deltaTool.ExtraContent
		}
	}
	return nil
}

func (output *chatOutput) addThinking(delta chatDelta) error {
	// 同一增量可能携带多个同义字段，按 pi-ai 的顺序只取第一个。
	reason, field := delta.ReasoningContent, "reasoning_content"
	if reason == "" {
		reason, field = delta.Reasoning, "reasoning"
	}
	if reason == "" {
		reason, field = delta.ReasoningText, "reasoning_text"
	}
	replay := chatReplay{ReasoningDetails: delta.ReasoningDetails}
	if output.replay.value.Field == "" && reason != "" {
		replay.Field = field
	}
	if presentJSON(delta.ReasoningOpaque) {
		replay.ReasoningOpaque = delta.ReasoningOpaque
	}
	if presentJSON(delta.ExtraContent) {
		replay.ExtraContent = delta.ExtraContent
	}
	event := &commonv1.ItemDelta{Thinking: reason}
	if replay.Field != "" || len(replay.ReasoningDetails) > 0 || len(replay.ReasoningOpaque) > 0 || len(replay.ExtraContent) > 0 {
		if err := output.replay.add(replay); err != nil {
			return err
		}
		// 未完成条目只追加本次收到的一行。回放时按相同规则合并。
		data, err := json.Marshal(replay)
		if err != nil {
			return fmt.Errorf("编码 Chat Completions 推理增量: %w", err)
		}
		event.ProviderDataDelta = append(data, '\n')
	}
	if reason == "" && len(event.GetProviderDataDelta()) == 0 {
		return nil
	}
	return output.appendText(&output.thinking, event)
}

func (output *chatOutput) appendText(block *streamedChatText, delta *commonv1.ItemDelta) error {
	if block.id == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		block.id = id.String()
		item := assistantItem(block.id, output.model, "")
		if block == &output.thinking {
			item = thinkingItem(block.id, output.model, "")
		}
		if err := output.send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: item}}); err != nil {
			return err
		}
	}
	block.text.WriteString(delta.GetThinking())
	block.text.WriteString(delta.GetText())
	delta.ItemId = block.id
	return output.send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemDelta{ItemDelta: delta}})
}

func (output *chatOutput) complete(ctx context.Context, needsFinishReason bool) (*commonv1.RunFinished, error) {
	if output.failed {
		return modelFailure(commonv1.ModelErrorCode_MODEL_SERVER_ERROR, output.hasOutput()), nil
	}
	reason := output.finish
	if reason == commonv1.FinishReason_FINISH_REASON_UNSPECIFIED {
		if needsFinishReason {
			return transportFailure(ctx, nil, output.hasOutput()), nil
		}
		reason = commonv1.FinishReason_FINISH_REASON_STOP
		if len(output.tools) != 0 {
			reason = commonv1.FinishReason_FINISH_REASON_TOOL_CALLS
		}
	}
	tools, err := output.toolItems()
	if err != nil {
		return transportFailure(ctx, err, output.hasOutput()), nil
	}
	if output.thinking.id != "" {
		if err := output.replay.flushDetail(); err != nil {
			return nil, err
		}
		item := thinkingItem(output.thinking.id, output.model, output.thinking.text.String())
		thinkingFinish := reason
		if output.answer.id != "" || len(tools) > 0 {
			thinkingFinish = commonv1.FinishReason_FINISH_REASON_STOP
		}
		if err := output.completeItem(item, thinkingFinish, output.replay.value); err != nil {
			return nil, err
		}
	}
	if output.answer.id != "" {
		item := assistantItem(output.answer.id, output.model, output.answer.text.String())
		if err := output.completeItem(item, reason, chatReplay{}); err != nil {
			return nil, err
		}
	}
	for _, tool := range tools {
		if err := output.send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: tool}}); err != nil {
			return nil, err
		}
	}
	if usage := output.usage; usage != nil {
		if err := output.send(&commonv1.RunEvent{Event: &commonv1.RunEvent_Usage{Usage: &commonv1.TokenUsage{
			InputTokens: usage.Input, OutputTokens: usage.Output, TotalTokens: usage.Total, ThinkingTokens: usage.Details.Reasoning,
		}}}); err != nil {
			return nil, err
		}
	}
	return &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED, FinishReason: reason}, nil
}

func (output *chatOutput) toolItems() ([]*commonv1.ConversationItem, error) {
	indexes := make([]int, 0, len(output.tools))
	for index := range output.tools {
		indexes = append(indexes, index)
	}
	slices.Sort(indexes)
	items := make([]*commonv1.ConversationItem, 0, len(indexes))
	for _, index := range indexes {
		tool := output.tools[index]
		args := &structpb.Struct{}
		if err := args.UnmarshalJSON([]byte(tool.arguments.String())); err != nil {
			return nil, fmt.Errorf("解析 Chat Completions 工具参数: %w", err)
		}
		if tool.id == "" || tool.name == "" {
			return nil, fmt.Errorf("Chat Completions 工具调用 %d 不完整", index)
		}
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		item := &commonv1.ConversationItem{Id: id.String(), Model: output.model, Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
			Content: &commonv1.ConversationItem_ToolCall{ToolCall: &commonv1.ToolCallItem{
				CallId: "call_" + strings.ReplaceAll(id.String(), "-", ""), Name: tool.name, Arguments: args,
			}},
		}
		if err := storeChatReplay(item, chatReplay{ToolCallID: tool.id, ExtraContent: tool.signature}); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, nil
}

func (output *chatOutput) completeItem(item *commonv1.ConversationItem, reason commonv1.FinishReason, replay chatReplay) error {
	markStreamItemFinished(item, reason)
	if err := storeChatReplay(item, replay); err != nil {
		return err
	}
	return output.send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}})
}

func markStreamItemFinished(item *commonv1.ConversationItem, reason commonv1.FinishReason) {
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
}

func storeChatReplay(item *commonv1.ConversationItem, replay chatReplay) error {
	data, err := json.Marshal(replay)
	if err != nil {
		return fmt.Errorf("编码 Chat Completions 回放数据: %w", err)
	}
	if string(data) != "{}" {
		item.ProviderData = &commonv1.ProviderData{Model: item.GetModel(), Data: data}
	}
	return nil
}

func presentJSON(value json.RawMessage) bool {
	return len(value) > 0 && string(value) != "null"
}

func thinkingItem(id string, model *commonv1.ModelRef, text string) *commonv1.ConversationItem {
	return &commonv1.ConversationItem{Id: id, Model: model, Content: &commonv1.ConversationItem_Thinking{
		Thinking: &commonv1.ThinkingItem{Text: text},
	}}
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
