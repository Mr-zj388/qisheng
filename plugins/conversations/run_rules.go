package conversations

import (
	"slices"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
)

const (
	continueInstruction = "从中断处接着写"
	userStoppedMarker   = "<turn_aborted>\nThe user interrupted the previous turn on purpose.\n</turn_aborted>"
	interruptedMarker   = "<turn_aborted>\nThe previous turn was interrupted because the process exited.\n</turn_aborted>"
)

func canContinue(status commonv1.RunStatus) bool {
	return status == commonv1.RunStatus_RUN_STATUS_STOPPED || status == commonv1.RunStatus_RUN_STATUS_INTERRUPTED
}

func appendContext(items []*commonv1.ConversationItem, record *conversationsv1.ConversationEvent) []*commonv1.ConversationItem {
	switch {
	case record.GetSystemPromptChanged() != nil:
		// 旧提示词下的思考签名不再适用于新上下文。
		return slices.DeleteFunc(items, func(item *commonv1.ConversationItem) bool {
			return item.GetThinking() != nil
		})
	case record.GetQuestion().GetItem() != nil:
		return append(items, record.GetQuestion().GetItem())
	case record.GetRun().GetContextCompacted() != nil:
		return applyCompaction(items, record)
	case record.GetRun().GetItemCompleted() != nil:
		item := record.GetRun().GetItemCompleted()
		if item.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR {
			return append(items, item)
		}
	case record.GetRun().GetRetryScheduled() != nil:
		// 已结束的思考也可能缺少同次尝试的回答，不能配给下一次尝试。
		for len(items) > 0 && items[len(items)-1].GetThinking() != nil {
			items = items[:len(items)-1]
		}
	case record.GetRun().GetRunFinished() != nil && !record.GetRun().GetRunFinished().GetIsCompaction():
		// 终态紧跟未完成条目。没有输出时，仍让模型知道上一轮为何结束。
		switch record.GetRun().GetRunFinished().GetStatus() {
		case commonv1.RunStatus_RUN_STATUS_STOPPED:
			return append(items, userMessage(record.GetId(), userStoppedMarker))
		case commonv1.RunStatus_RUN_STATUS_INTERRUPTED:
			return append(items, userMessage(record.GetId(), interruptedMarker))
		}
	}
	return items
}

func userMessage(id, text string) *commonv1.ConversationItem {
	return userMessageWithAttachments(id, text, nil)
}

func userMessageWithAttachments(id, text string, attachmentIDs []string) *commonv1.ConversationItem {
	refs := make([]*commonv1.ImageReference, 0, len(attachmentIDs))
	for _, attachmentID := range attachmentIDs {
		refs = append(refs, &commonv1.ImageReference{AttachmentId: attachmentID})
	}
	return userMessageWithImageRefs(id, text, refs)
}

func userMessageWithImageRefs(id, text string, images []*commonv1.ImageReference) *commonv1.ConversationItem {
	parts := make([]*commonv1.MessageContent, 0, len(images)+1)
	if text != "" {
		parts = append(parts, textContent(text))
	}
	for _, image := range images {
		parts = append(parts, &commonv1.MessageContent{
			Content: &commonv1.MessageContent_Image{Image: image},
		})
	}
	return &commonv1.ConversationItem{
		Id: id, Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
		Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
			Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: parts,
		}},
	}
}

func textContent(text string) *commonv1.MessageContent {
	return &commonv1.MessageContent{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}
}
