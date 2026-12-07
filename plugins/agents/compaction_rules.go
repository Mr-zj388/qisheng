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

func estimateItemTokens(item *commonv1.ConversationItem) int64 {
	tokens := int64(tokenFramingOverhead)
	switch {
	case item.GetMessage() != nil:
		for _, part := range item.GetMessage().GetContent() {
			tokens += estimateTextTokens(part.GetText().GetText()) + tokenFramingOverhead
		}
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
			tokens += estimateItemTokens(item)
		}
	}
	return tokens
}

// 由末尾往前保留完整条目，越过额度的那条也保留原文。
// 思考不会跨过压缩点，所以不占保留额度。
func selectCompactionPrefix(items []*commonv1.ConversationItem, retainTokens int64, interruptions map[string]bool) int {
	for i := len(items) - 1; i > 0; i-- {
		if items[i].GetThinking() == nil && !interruptions[items[i].GetId()] {
			retainTokens -= estimateItemTokens(items[i])
			if retainTokens <= 0 {
				return i
			}
		}
	}
	return 0
}

func summaryBudget(items []*commonv1.ConversationItem, systemPrompt string, budget int64) int64 {
	remaining := budget - estimateSystemTokens(systemPrompt) - estimateTextTokens(modelcontext.FrameSummary("")) - 2*tokenFramingOverhead
	for _, item := range items {
		if item.GetThinking() == nil {
			remaining -= estimateItemTokens(item)
		}
	}
	return remaining
}
