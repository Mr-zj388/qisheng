package agents

import (
	"strings"

	"github.com/Mr-zj388/qisheng/pkg/modelcontext"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"google.golang.org/protobuf/proto"
)

const (
	compactionHeadroomTokens = 65_536
	compactionThresholdPct   = 80
	compactionRetainPct      = 16
	charsPerToken            = 4
	tokenFramingOverhead     = 4
	compactionImageText      = "[图片]"
	// 参照 Claude 标准分辨率单图上限 1,568 个视觉 token 向上取整，按引用次数预留。
	// 这是常见看图副本的规划值，高分辨率模型的实际用量可能更高。
	estimatedImageTokens = 1_600
)

// 沿用 DSH 的四个 UTF-16 代码单元约一个 token，以及角色和内容块的开销。
func estimateTextTokens(text string) int64 {
	var units int64
	for _, char := range text {
		units++
		if char > 0xffff {
			units++
		}
	}
	return (units + charsPerToken - 1) / charsPerToken
}

func compactionContent(item *commonv1.ConversationItem) []*commonv1.MessageContent {
	if result := item.GetToolResult(); result != nil {
		return result.GetContent()
	}
	return item.GetMessage().GetContent()
}

func estimateItemTokens(item *commonv1.ConversationItem, imageTokens int64) int64 {
	tokens := int64(tokenFramingOverhead)
	switch {
	case item.GetMessage() != nil, item.GetToolResult() != nil:
		for _, part := range compactionContent(item) {
			tokens += tokenFramingOverhead
			if part.GetImage() != nil {
				tokens += imageTokens
			} else {
				tokens += estimateTextTokens(part.GetText().GetText())
			}
		}
	case item.GetToolCall() != nil:
		call := item.GetToolCall()
		arguments := call.GetRawArguments()
		if arguments == "" && call.GetArguments() != nil {
			// 旧条目只有结构化参数，按发送时的 JSON 表示估算。
			data, err := call.GetArguments().MarshalJSON()
			if err != nil {
				// 无法表示为 JSON 时仍按已有参数体积预留空间。
				tokens += int64(proto.Size(call.GetArguments()))
			} else {
				arguments = string(data)
			}
		}
		tokens += estimateTextTokens(call.GetName()) + estimateTextTokens(arguments) + tokenFramingOverhead
	case item.GetThinking() != nil:
		tokens += estimateTextTokens(item.GetThinking().GetText()) + tokenFramingOverhead
	case item.GetCompaction() != nil:
		tokens += estimateTextTokens(modelcontext.FrameSummary(item.GetCompaction().GetSummary())) + tokenFramingOverhead
	}
	return tokens
}

func estimateSystemTokens(prompt string) int64 {
	if prompt == "" {
		return 0
	}
	return estimateTextTokens(prompt) + tokenFramingOverhead
}

func estimateContextTokens(request *agentsv1.PlanCompactionRequest) int64 {
	var tokens int64
	items := request.GetItems()
	sameModel := proto.Equal(request.GetModel(), request.GetLastAnswer().GetModel())
	prompt := strings.TrimSpace(request.GetSystemPrompt())
	if usage := request.GetLastUsage().GetInputTokens(); usage > 0 &&
		sameModel && prompt == strings.TrimSpace(request.GetLastAnswer().GetSystemPrompt()) {
		tokens = int64(usage)
		items = items[request.GetLastInputItemCount():]
	} else {
		tokens = estimateSystemTokens(request.GetSystemPrompt())
	}
	for _, item := range items {
		if item.GetThinking() == nil || proto.Equal(item.GetModel(), request.GetModel()) {
			tokens += estimateItemTokens(item, estimatedImageTokens)
		}
	}
	return tokens
}

// 由末尾往前保留完整条目，越过额度的那条也保留原文。
// 活跃工具批次保留对应思考及签名，在摘要预算里一并计入。
func selectCompactionPrefix(items []*commonv1.ConversationItem, retainTokens int64, interruptions map[string]bool) int {
	for i := len(items) - 1; i > 0; i-- {
		if items[i].GetThinking() == nil && !interruptions[items[i].GetId()] {
			retainTokens -= estimateItemTokens(items[i], estimatedImageTokens)
			if retainTokens <= 0 {
				return alignToolBatch(items, i)
			}
		}
	}
	return 0
}

// 输出截断的调用可能没有结果，只有位于调用之后的结果才能与之配对。
func toolResultPositions(items []*commonv1.ConversationItem) map[string]int {
	lastResult := make(map[string]int)
	for i, item := range items {
		if result := item.GetToolResult(); result != nil {
			lastResult[result.GetCallId()] = i
		}
	}
	return lastResult
}

// 同一批调用可以交错返回结果。只有待配对的调用全部结束，才允许从下一批开始保留。
func alignToolBatch(items []*commonv1.ConversationItem, cut int) int {
	lastResult := toolResultPositions(items)
	start := 0
	pending := make(map[string]bool)
	for i, item := range items {
		if i == cut && len(pending) > 0 {
			return start
		}
		// 连续的助手文字与思考可能和随后的调用组成同一条上游消息。
		if item.GetThinking() != nil || item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT {
			continue
		}
		call := item.GetToolCall()
		paired := call != nil && lastResult[call.GetCallId()] > i
		if i >= cut {
			if paired {
				return start
			}
			break
		}
		if paired {
			pending[call.GetCallId()] = true
		}
		if result := item.GetToolResult(); result != nil {
			delete(pending, result.GetCallId())
		}
		if len(pending) == 0 {
			start = i + 1
		}
	}
	return cut
}

// 末尾仍为工具结果时，最后一条助手消息必须连同思考和签名一起回放。
func activeToolStart(items []*commonv1.ConversationItem) int {
	i := len(items)
	for i > 0 && items[i-1].GetToolResult() != nil {
		i--
	}
	if i == len(items) {
		return i
	}
	for i > 0 && (items[i-1].GetThinking() != nil || items[i-1].GetToolCall() != nil || items[i-1].GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT) {
		i--
	}
	return i
}

func summaryBudget(items []*commonv1.ConversationItem, systemPrompt string, budget int64) int64 {
	remaining := budget - estimateSystemTokens(systemPrompt) - estimateTextTokens(modelcontext.FrameSummary("")) - 2*tokenFramingOverhead
	active := activeToolStart(items)
	for i, item := range items {
		if item.GetThinking() == nil || i >= active {
			remaining -= estimateItemTokens(item, estimatedImageTokens)
		}
	}
	return remaining
}
