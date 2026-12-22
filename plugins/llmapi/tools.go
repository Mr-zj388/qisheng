package llmapi

import (
	"encoding/json"
	"strings"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// 上游的标识和签名仅用于同源回放，不作为工作台跨轮关联结果的 call_id。
type toolReplay struct {
	ToolCallID   string          `json:"tool_call_id,omitempty"`
	ItemID       string          `json:"item_id,omitempty"`
	ExtraContent json.RawMessage `json:"extra_content,omitempty"`
	Signature    string          `json:"thoughtSignature,omitempty"`
}

type streamedTool struct {
	index     int
	id, name  string
	model     *commonv1.ModelRef
	replay    toolReplay
	arguments strings.Builder
}

func (tool *streamedTool) item() *commonv1.ConversationItem {
	call := &commonv1.ToolCallItem{
		CallId: "call_" + strings.ReplaceAll(tool.id, "-", ""), Name: tool.name, RawArguments: tool.arguments.String(),
	}
	// 结构化参数仅供兼容；坏参数仍交给工具步进生成错误结果，让模型修正。
	if call.RawArguments != "" {
		args := new(structpb.Struct)
		if args.UnmarshalJSON([]byte(call.RawArguments)) == nil {
			call.Arguments = args
		}
	}
	return &commonv1.ConversationItem{Id: tool.id, Model: tool.model, Content: &commonv1.ConversationItem_ToolCall{ToolCall: call}}
}

func (tool *streamedTool) appendArguments(delta string, send func(*commonv1.RunEvent) error) error {
	if tool.id == "" {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		tool.id = id.String()
		if err := send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemStarted{ItemStarted: tool.item()}}); err != nil {
			return err
		}
	}
	if delta == "" {
		return nil
	}
	tool.arguments.WriteString(delta)
	return send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemDelta{ItemDelta: &commonv1.ItemDelta{ItemId: tool.id, ToolArgumentsDelta: delta}}})
}

func (tool *streamedTool) complete(reason commonv1.FinishReason, send func(*commonv1.RunEvent) error) error {
	item := tool.item()
	data, err := json.Marshal(tool.replay)
	if err != nil {
		return err
	}
	if string(data) != "{}" {
		item.ProviderData = &commonv1.ProviderData{Model: tool.model, Data: data}
	}
	markStreamItemFinished(item, reason)
	return send(&commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}})
}

func replayTool(item *commonv1.ConversationItem, model *commonv1.ModelRef) toolReplay {
	var replay toolReplay
	if data := item.GetProviderData(); proto.Equal(data.GetModel(), model) && len(data.GetData()) > 0 {
		if json.Unmarshal(data.GetData(), &replay) != nil {
			return toolReplay{}
		}
	}
	return replay
}

func (replay toolReplay) callID(call *commonv1.ToolCallItem) string {
	if replay.ToolCallID != "" {
		return replay.ToolCallID
	}
	return call.GetCallId()
}

func toolArguments(call *commonv1.ToolCallItem) string {
	if call.GetRawArguments() != "" || call.GetArguments() == nil {
		return call.GetRawArguments()
	}
	raw, _ := call.GetArguments().MarshalJSON()
	return string(raw)
}

// Anthropic 和 Gemini 要求对象。直接回放合法原文，避免大整数经 Struct 转换后丢精度。
func objectArguments(call *commonv1.ToolCallItem) json.RawMessage {
	raw := strings.TrimSpace(toolArguments(call))
	if strings.HasPrefix(raw, "{") && json.Valid([]byte(raw)) {
		return json.RawMessage(raw)
	}
	return json.RawMessage("{}")
}

func (request chatInput) supports(key string, fallback bool) bool {
	if field := request.GetModel().GetCompatibility().GetFields()[key]; field != nil {
		return field.GetBoolValue()
	}
	return fallback
}

// 无参数工具也要给要求输入对象的上游发送有效的 Schema。
func toolSchema(tool *modelsv1.ToolDefinition) map[string]any {
	if schema := tool.GetInputSchema(); schema != nil {
		return schema.AsMap()
	}
	return map[string]any{"type": "object", "properties": map[string]any{}}
}

func openAITools(request chatInput, nested bool) ([]any, any) {
	chat := request.GetChat()
	var tools []any
	supportsStrict := request.supports("supportsStrictMode", true)
	for _, tool := range chat.GetTools() {
		parameters := toolSchema(tool)
		if supportsStrict && tool.GetStrict() && tool.GetInputSchema() == nil {
			parameters["additionalProperties"] = false
		}
		def := map[string]any{"name": tool.GetName(), "description": tool.GetDescription(), "parameters": parameters}
		// Responses 省略 strict 可能开启严格模式，普通工具也要显式传 false。
		if supportsStrict && (!nested || tool.GetStrict()) {
			def["strict"] = tool.GetStrict()
		}
		if nested {
			def = map[string]any{"type": "function", "function": def}
		} else {
			def["type"] = "function"
		}
		tools = append(tools, def)
	}
	if len(tools) == 0 {
		return nil, nil
	}
	choice := chat.GetToolChoice()
	switch choice.GetMode() {
	case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NONE:
		return tools, "none"
	case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_REQUIRED:
		return tools, "required"
	case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED:
		if nested {
			return tools, map[string]any{"type": "function", "function": map[string]string{"name": choice.GetName()}}
		}
		return tools, map[string]string{"type": "function", "name": choice.GetName()}
	default:
		return tools, "auto"
	}
}
