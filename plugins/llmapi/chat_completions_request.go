package llmapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type chatCompatibility struct {
	developerRole, reasoningEffort, usageInStreaming, finishReason, reasoningContent, thinkingAsText bool
	maxTokensField, thinkingFormat                                                                   string
	chatTemplate                                                                                     map[string]*structpb.Value
}

func chatCompat(model *modelsv1.Model) chatCompatibility {
	fields := model.GetCompatibility().GetFields()
	format := fields["thinkingFormat"].GetStringValue()
	maxTokens := fields["maxTokensField"].GetStringValue()
	if maxTokens == "" {
		maxTokens = "max_completion_tokens"
	}
	effort := format != "zai" && format != "together"
	if value := fields["supportsReasoningEffort"]; value != nil {
		effort = value.GetBoolValue()
	}
	template := fields["chatTemplateKwargs"].GetStructValue()
	if format == "baseten" {
		template = fields["chatTemplateArgs"].GetStructValue()
	}
	return chatCompatibility{
		developerRole:    fields["supportsDeveloperRole"].GetBoolValue(),
		reasoningEffort:  effort,
		usageInStreaming: fields["supportsUsageInStreaming"] == nil || fields["supportsUsageInStreaming"].GetBoolValue(),
		finishReason:     fields["supportsFinishReason"] == nil || fields["supportsFinishReason"].GetBoolValue(),
		reasoningContent: fields["requiresReasoningContentOnAssistantMessages"].GetBoolValue(),
		thinkingAsText:   fields["requiresThinkingAsText"].GetBoolValue(),
		maxTokensField:   maxTokens,
		thinkingFormat:   format,
		chatTemplate:     template.GetFields(),
	}
}

func (compat chatCompatibility) addThinking(body map[string]any, level string) {
	if compat.thinkingFormat == "chat-template" || compat.thinkingFormat == "baseten" {
		compat.addTemplate(body, level)
		if compat.thinkingFormat == "chat-template" {
			return
		}
	}
	if level == "" {
		return
	}
	enabled := level != "none" && level != "off"
	mode := "disabled"
	if enabled {
		mode = "enabled"
	}
	effort := level
	if !enabled {
		effort = "none"
	}
	switch compat.thinkingFormat {
	case "deepseek", "ant-ling":
		body["thinking"] = map[string]string{"type": mode}
	case "zai":
		thinking := map[string]any{"type": mode}
		if enabled {
			thinking["clear_thinking"] = false
		}
		body["thinking"] = thinking
	case "qwen":
		body["enable_thinking"] = enabled
	case "qwen-chat-template":
		body["chat_template_kwargs"] = map[string]bool{"enable_thinking": enabled, "preserve_thinking": true}
		return
	case "openrouter":
		body["reasoning"] = map[string]string{"effort": effort}
		return
	case "together":
		body["reasoning"] = map[string]bool{"enabled": enabled}
	case "string-thinking":
		body["thinking"] = effort
		return
	default:
		if compat.reasoningEffort && (compat.thinkingFormat != "baseten" || enabled) {
			body["reasoning_effort"] = effort
		}
		return
	}
	if enabled && level != "enabled" && compat.reasoningEffort {
		body["reasoning_effort"] = effort
	}
}

func (compat chatCompatibility) addTemplate(body map[string]any, level string) {
	args := make(map[string]any, len(compat.chatTemplate))
	enabled := level != "" && level != "none" && level != "off"
	for key, value := range compat.chatTemplate {
		variable := value.GetStructValue()
		if variable == nil {
			args[key] = value.AsInterface()
			continue
		}
		fields := variable.GetFields()
		if level == "" || (!enabled && fields["omitWhenOff"].GetBoolValue()) {
			continue
		}
		switch fields["$var"].GetStringValue() {
		case "thinking.enabled":
			args[key] = enabled
		case "thinking.effort":
			if enabled {
				args[key] = level
			}
		}
	}
	if len(args) != 0 {
		key := "chat_template_kwargs"
		if compat.thinkingFormat == "baseten" {
			key = "chat_template_args"
		}
		body[key] = args
	}
}

// chatReplay 只在 Chat Completions 内解释，各模型专有字段仍以原始 JSON 保存。
type chatReplay struct {
	Field            string            `json:"field,omitempty"`
	ReasoningDetails []json.RawMessage `json:"reasoning_details,omitempty"`
	ReasoningOpaque  json.RawMessage   `json:"reasoning_opaque,omitempty"`
	ExtraContent     json.RawMessage   `json:"extra_content,omitempty"`
}

func chatReplayFor(item *commonv1.ConversationItem, model *commonv1.ModelRef) (chatReplay, error) {
	var replay chatReplay
	data := item.GetProviderData()
	raw := data.GetData()
	if len(raw) == 0 || !proto.Equal(data.GetModel(), model) {
		return replay, nil
	}
	if raw[len(raw)-1] != '\n' {
		if err := json.Unmarshal(raw, &replay); err != nil {
			return replay, fmt.Errorf("解析 Chat Completions 回放数据: %w", err)
		}
		return replay, nil
	}
	// 停止或崩溃时，检查点保存的是逐行追加的推理增量。
	var partial chatReasoningReplay
	for line := range bytes.SplitSeq(raw[:len(raw)-1], []byte{'\n'}) {
		var delta chatReplay
		if err := json.Unmarshal(line, &delta); err != nil {
			return replay, fmt.Errorf("解析 Chat Completions 回放增量: %w", err)
		}
		if err := partial.add(delta); err != nil {
			return replay, err
		}
	}
	if err := partial.flushDetail(); err != nil {
		return replay, err
	}
	return partial.value, nil
}

func chatMessages(request chatInput, reasoningModel bool, compat chatCompatibility) ([]map[string]any, error) {
	chat := request.GetChat()
	items := chat.GetItems()
	if len(request.images) > 0 && !request.supports("supportsToolResultImages", false) {
		items = separateToolImages(items)
	}
	messages := make([]map[string]any, 0, len(items)+1)
	if prompt := chat.GetSystemPrompt(); prompt != "" {
		role := "system"
		if reasoningModel && compat.developerRole {
			role = "developer"
		}
		messages = append(messages, map[string]any{"role": role, "content": prompt})
	}
	model := chat.GetModel()
	toolIDs := make(map[string]string)
	var assistant *chatAssistant
	for _, item := range items {
		message := item.GetMessage()
		switch {
		case item.GetThinking() != nil, item.GetToolCall() != nil, message.GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT:
			if assistant != nil && (len(assistant.text) != 0 || len(assistant.tools) != 0) && item.GetToolCall() == nil {
				messages = assistant.appendTo(messages, compat)
				assistant = nil
			}
			if assistant == nil {
				assistant = &chatAssistant{}
			}
			if err := assistant.add(item, model, toolIDs); err != nil {
				return nil, err
			}
			continue
		}
		if assistant != nil {
			messages = assistant.appendTo(messages, compat)
			assistant = nil
		}
		switch {
		case message.GetRole() == commonv1.MessageRole_MESSAGE_ROLE_USER:
			content, err := openAIContent(message.GetContent(), request.images, false)
			if err != nil {
				return nil, err
			}
			messages = append(messages, map[string]any{"role": "user", "content": content})
		case item.GetToolResult() != nil:
			result := item.GetToolResult()
			content, err := openAIContent(result.GetContent(), request.images, false)
			if err != nil {
				return nil, err
			}
			id := toolIDs[result.GetCallId()]
			if id == "" {
				id = result.GetCallId()
			}
			messages = append(messages, map[string]any{"role": "tool", "tool_call_id": id, "content": content})
		case message != nil:
			return nil, fmt.Errorf("不支持的 Chat Completions 消息角色 %s", message.GetRole())
		}
	}
	if assistant != nil {
		messages = assistant.appendTo(messages, compat)
	}
	return messages, nil
}

func chatText(parts []*commonv1.MessageContent) (string, error) {
	var text strings.Builder
	for _, part := range parts {
		if part.GetText() == nil {
			return "", fmt.Errorf("Chat Completions 当前只支持文本消息")
		}
		text.WriteString(part.GetText().GetText())
	}
	return text.String(), nil
}

type chatAssistant struct {
	text     []string
	thinking []string
	replay   chatReplay
	tools    []map[string]any
}

func (assistant *chatAssistant) add(item *commonv1.ConversationItem, model *commonv1.ModelRef, toolIDs map[string]string) error {
	if call := item.GetToolCall(); call != nil {
		replay := replayTool(item, model)
		id := replay.callID(call)
		toolIDs[call.GetCallId()] = id
		tool := map[string]any{"id": id, "type": "function", "function": map[string]string{"name": call.GetName(), "arguments": toolArguments(call)}}
		if len(replay.ExtraContent) > 0 {
			tool["extra_content"] = replay.ExtraContent
		}
		assistant.tools = append(assistant.tools, tool)
		return nil
	}
	replay, err := chatReplayFor(item, model)
	if err != nil {
		return err
	}
	if thinking := item.GetThinking(); thinking != nil {
		if value := thinking.GetText(); strings.TrimSpace(value) != "" {
			assistant.thinking = append(assistant.thinking, value)
			if assistant.replay.Field == "" {
				assistant.replay.Field = replay.Field
			}
		}
		assistant.replay.ReasoningDetails = append(assistant.replay.ReasoningDetails, replay.ReasoningDetails...)
		if len(replay.ReasoningOpaque) > 0 {
			assistant.replay.ReasoningOpaque = replay.ReasoningOpaque
		}
	} else {
		text, err := chatText(item.GetMessage().GetContent())
		if err != nil {
			return err
		}
		assistant.text = append(assistant.text, text)
	}
	if len(replay.ExtraContent) > 0 {
		assistant.replay.ExtraContent = replay.ExtraContent
	}
	return nil
}

func (assistant *chatAssistant) appendTo(messages []map[string]any, compat chatCompatibility) []map[string]any {
	answer := strings.Join(assistant.text, "")
	if strings.TrimSpace(answer) == "" && len(assistant.tools) == 0 {
		return messages
	}
	message := map[string]any{"role": "assistant", "content": nil}
	if answer != "" {
		message["content"] = answer
	}
	if len(assistant.tools) > 0 {
		message["tool_calls"] = assistant.tools
	}
	thinking := strings.Join(assistant.thinking, "\n")
	asText := compat.thinkingAsText && thinking != ""
	if asText {
		parts := []map[string]string{{"type": "text", "text": strings.Join(assistant.thinking, "\n\n")}}
		if answer != "" {
			parts = append(parts, map[string]string{"type": "text", "text": answer})
		}
		message["content"] = parts
	}
	replay := assistant.replay
	switch {
	case len(replay.ReasoningDetails) > 0:
		message["reasoning_details"] = replay.ReasoningDetails
	case len(replay.ReasoningOpaque) > 0:
		message["reasoning_opaque"] = replay.ReasoningOpaque
	case !asText && thinking != "" && compat.thinkingFormat == "openrouter" && (replay.Field == "" || replay.Field == "reasoning_content"):
		message["reasoning"] = thinking
	case !asText && thinking != "" && (replay.Field == "reasoning" || replay.Field == "reasoning_text"):
		message[replay.Field] = thinking
	}
	if len(replay.ExtraContent) > 0 {
		message["extra_content"] = replay.ExtraContent
	}
	if compat.reasoningContent {
		message["reasoning_content"] = ""
		if !asText && len(replay.ReasoningDetails) == 0 && len(replay.ReasoningOpaque) == 0 &&
			(replay.Field == "" || replay.Field == "reasoning_content") {
			message["reasoning_content"] = thinking
		}
	}
	return append(messages, message)
}
