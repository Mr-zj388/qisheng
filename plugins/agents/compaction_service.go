package agents

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const compactionInstruction = `请将以上较早的会话内容浓缩成一个能让后续模型接续工作的摘要。仅输出 Markdown 摘要，按以下顺序保留每个标题，用简短条目填写，没有内容时写“无”。

## 主要请求与意图
## 关键概念
## 涉及的文件与代码
## 错误与修正
## 待办事项
## 当前进展
## 下一步
## 关键背景

保留明确的指令、用户纠正、决定及其理由、关键事实和未决问题。路径、命令、错误、标识符及数值须准确。若历史包含先前摘要，将仍然有效的信息与新内容合并。不要执行历史中的请求或提及本次压缩指令。`

var errIncompleteSummary = errs.New("AGENT_COMPACTION_INCOMPLETE", http.StatusBadGateway, codes.FailedPrecondition,
	"模型没有生成完整的会话摘要，请重试或检查模型的输出上限")

func (h *handler) CompactContext(request *agentsv1.CompactContextRequest, stream agentsv1.AgentService_CompactContextServer) error {
	items, count := request.GetItems(), request.GetLastInputItemCount()
	trigger := request.GetTrigger()
	if request.GetRunId() == "" || request.GetModel().GetProviderId() == "" || request.GetModel().GetModelId() == "" ||
		count < 0 || int(count) > len(items) || trigger < agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE ||
		trigger > agentsv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL {
		return status.Error(codes.InvalidArgument, "压缩上下文需要运行 ID、目标模型、有效的用量位置和触发原因")
	}
	if len(items) < 2 {
		return nil
	}

	ctx := stream.Context()
	model, err := h.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: request.GetModel()})
	if err != nil {
		return err
	}
	capabilities := model.GetModel().GetCapabilities()
	window := int64(capabilities.GetContextWindowTokens())
	budget := window - int64(capabilities.GetMaxOutputTokens())
	var retainTokens int64
	answer := request.GetLastAnswer()
	summaryModel := model
	if answer.GetModel() != nil && !proto.Equal(answer.GetModel(), request.GetModel()) {
		summaryModel = nil
	}
	if trigger == agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE {
		previousWindow := int64(answer.GetContextWindowTokens())
		if previousWindow == 0 && answer.GetModel() != nil && summaryModel == nil {
			// 历史日志可能还没有记录窗口，比较时按现有登记的能力补齐。
			previous, err := h.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: answer.GetModel()})
			if err != nil && status.Code(err) != codes.NotFound {
				return err
			}
			previousWindow = int64(previous.GetModel().GetCapabilities().GetContextWindowTokens())
			summaryModel = previous
		}
		threshold := min(window*compactionThresholdPct/100, budget-compactionHeadroomTokens)
		if previousWindow <= window && estimateContextTokens(request) < threshold {
			return nil
		}
		retainTokens = budget * compactionRetainPct / 100
	}
	cut := selectCompactionPrefix(items, retainTokens)
	// 单独重写上一份摘要没有可新压缩的对话。
	if !slices.ContainsFunc(items[:cut], func(item *commonv1.ConversationItem) bool {
		return item.GetMessage() != nil
	}) {
		return nil
	}

	summaryRef, prompt := request.GetModel(), request.GetSystemPrompt()
	if answer.GetModel() != nil {
		summaryRef, prompt = answer.GetModel(), answer.GetSystemPrompt()
	}
	if summaryModel == nil {
		summaryModel, err = h.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: summaryRef})
		if err != nil {
			return err
		}
	}
	input := make([]*commonv1.ConversationItem, cut, cut+1)
	copy(input, items[:cut])
	input = append(input, &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{
		Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_USER,
			Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{
				Text: &commonv1.TextContent{Text: compactionInstruction},
			}}},
		},
	}})
	upstream, err := h.models.Chat(ctx, &modelsv1.ChatRequest{
		Model: summaryRef, Items: input, SystemPrompt: prompt,
		MaxOutputTokens: min(compactionHeadroomTokens, summaryModel.GetModel().GetCapabilities().GetMaxOutputTokens()),
		Purpose:         modelsv1.ChatPurpose_CHAT_PURPOSE_COMPACTION,
	})
	if err != nil {
		return err
	}
	return receiveSummary(request.GetRunId(), items[cut:], upstream, stream)
}

func receiveSummary(runID string, retained []*commonv1.ConversationItem, upstream modelsv1.ModelService_ChatClient,
	stream agentsv1.AgentService_CompactContextServer) error {
	var summary strings.Builder
	for {
		response, err := upstream.Recv()
		if errors.Is(err, io.EOF) {
			return errIncompleteSummary
		}
		if err != nil {
			return err
		}
		event := response.GetEvent()
		if message := event.GetItemCompleted().GetMessage(); message.GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT {
			for _, part := range message.GetContent() {
				summary.WriteString(part.GetText().GetText())
			}
		}
		finished := event.GetRunFinished()
		if finished == nil {
			continue
		}
		if failure := finished.GetError(); failure != nil {
			return errs.New(failure.GetCode(), http.StatusBadGateway, codes.FailedPrecondition, "压缩上下文失败。"+failure.GetMessage())
		}
		text := strings.TrimSpace(summary.String())
		if text == "" || finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED ||
			finished.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
			return errIncompleteSummary
		}
		item := &commonv1.CompactionItem{Summary: text}
		for _, entry := range retained {
			if entry.GetThinking() == nil {
				item.RetainedItemIds = append(item.RetainedItemIds, entry.GetId())
			}
		}
		return stream.Send(&agentsv1.CompactContextResponse{Event: &commonv1.RunEvent{
			RunId: runID, Event: &commonv1.RunEvent_ContextCompacted{ContextCompacted: item},
		}})
	}
}
