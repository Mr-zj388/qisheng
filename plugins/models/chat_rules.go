package models

import (
	"strings"

	"github.com/Mr-zj388/qisheng/pkg/modelcontext"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/proto"
)

func textPart(text string) *commonv1.MessageContent {
	return &commonv1.MessageContent{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}
}

// 只替换本次发给提供方的条目，调用方仍可用原历史切换回支持工具和看图的模型。
func applyChatCapabilities(chat *modelsv1.ChatRequest, source *modelsv1.ChatRequest, caps *modelsv1.ModelCapabilities) error {
	if caps.GetSupportsTools() {
		if err := validateTools(source); err != nil {
			return err
		}
		chat.Tools, chat.ToolChoice = source.GetTools(), source.GetToolChoice()
	}
	chat.ImageHandles = make(map[string]*modelsv1.ImageHandle)
	// 历史中断或输出截断可能留下孤立调用。与摘要一样仅在请求副本中降级。
	paired := make(map[string]int)
	for i, item := range chat.GetItems() {
		if r := item.GetToolResult(); r != nil {
			paired[r.GetCallId()] = i
		}
	}
	var total modelcontext.ImageBudget
	for i, item := range chat.GetItems() {
		call := item.GetToolCall()
		if call != nil && (!caps.GetSupportsTools() || paired[call.GetCallId()] <= i) || !caps.GetSupportsTools() && item.GetToolResult() != nil {
			message := &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT}
			if call := item.GetToolCall(); call != nil {
				message.Content = []*commonv1.MessageContent{textPart("[工具调用：" + call.GetName() + "]")}
			} else {
				result := item.GetToolResult()
				label := "[工具结果]"
				if result.GetIsError() {
					label = "[工具错误]"
				}
				message.Role = commonv1.MessageRole_MESSAGE_ROLE_USER
				message.Content = append([]*commonv1.MessageContent{textPart(label)}, result.GetContent()...)
			}
			item = &commonv1.ConversationItem{Id: item.GetId(), Status: item.GetStatus(), Content: &commonv1.ConversationItem_Message{Message: message}}
			chat.Items[i] = item
		}
		parts := item.GetMessage().GetContent()
		if result := item.GetToolResult(); result != nil {
			parts = result.GetContent()
		}
		cloned := false
		for j, part := range parts {
			if part.GetImage() == nil {
				continue
			}
			if !caps.GetSupportsImageInput() {
				if chat.GetNewUserItemId() != "" && item.GetId() == chat.GetNewUserItemId() && item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_USER {
					return &modelcontext.InputError{Code: "MODEL_VISION_UNSUPPORTED", Message: "当前模型不支持看图，请移除图片或切换模型"}
				}
				if !cloned {
					cloned = true
					item = proto.CloneOf(item)
					chat.Items[i] = item
					if result := item.GetToolResult(); result != nil {
						parts = result.Content
					} else {
						parts = item.GetMessage().Content
					}
				}
				parts[j] = textPart("[图片]")
				continue
			}
			id := part.GetImage().GetAttachmentId()
			image := source.GetImageHandles()[id]
			if id == "" || image.GetHandle() == "" {
				return modelcontext.InvalidAttachment
			}
			if failure := total.Add(image.GetSizeBytes(), image.GetMimeType()); failure != nil {
				return failure
			}
			chat.ImageHandles[id] = image
		}
	}
	return nil
}

func validateTools(chat *modelsv1.ChatRequest) error {
	invalid := &modelcontext.InputError{Code: "MODEL_TOOL_CHOICE_INVALID", Message: "工具定义或工具选择无效，请检查工具名称和选择方式"}
	names := make(map[string]bool)
	for _, tool := range chat.GetTools() {
		name := tool.GetName()
		if strings.TrimSpace(name) == "" || names[name] {
			return invalid
		}
		names[name] = true
	}
	choice := chat.GetToolChoice()
	switch choice.GetMode() {
	case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED:
		if names[choice.GetName()] {
			return nil
		}
	case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_REQUIRED:
		if len(names) > 0 && choice.GetName() == "" {
			return nil
		}
	case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_UNSPECIFIED, modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_AUTO, modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NONE:
		if choice.GetName() == "" {
			return nil
		}
	}
	return invalid
}
