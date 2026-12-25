package agents

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/Mr-zj388/qisheng/pkg/modelcontext"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var errIncompleteSummary = errs.New("AGENT_COMPACTION_INCOMPLETE", http.StatusBadGateway, codes.FailedPrecondition,
	"模型没有生成完整的会话摘要，请重试或检查模型的输出上限")

var (
	errCompactionWindow = errs.New(commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW.String(), http.StatusUnprocessableEntity, codes.ResourceExhausted,
		"当前模型的窗口无法同时容纳摘要、保留原文和回答，请选择上下文窗口更大的模型")
	errCompactionSourceWindow = errs.New(commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW.String(), http.StatusUnprocessableEntity, codes.ResourceExhausted,
		"摘要模型的窗口无法容纳需要压缩的历史，请选择上下文窗口更大的模型")
)

func (h *handler) PlanCompaction(ctx context.Context, request *agentsv1.PlanCompactionRequest) (*agentsv1.PlanCompactionResponse, error) {
	items, count := request.GetItems(), request.GetLastInputItemCount()
	targetRef, trigger := request.GetModel(), request.GetTrigger()
	if targetRef.GetProviderId() == "" || targetRef.GetModelId() == "" ||
		count < 0 || int(count) > len(items) || trigger < agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE ||
		trigger > agentsv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL {
		return nil, status.Error(codes.InvalidArgument, "压缩计划需要目标模型、有效的用量位置和触发原因")
	}
	result := &agentsv1.PlanCompactionResponse{}
	if len(items) < 2 {
		return result, nil
	}
	target, err := h.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: targetRef})
	if err != nil {
		return nil, err
	}
	capabilities := target.GetModel().GetCapabilities()
	window := int64(capabilities.GetContextWindowTokens())
	budget := window - int64(capabilities.GetMaxOutputTokens())

	answer := request.GetLastAnswer()
	previousWindow := int64(answer.GetContextWindowTokens())
	var previous *modelsv1.GetModelResponse
	differentModel := answer.GetModel() != nil && !proto.Equal(answer.GetModel(), targetRef)
	// 旧日志缺少窗口时，从目前仍存在的模型补齐。保留已停用模型的窗口信息用于比较。
	if differentModel && previousWindow == 0 && trigger == agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE {
		previous, err = h.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: answer.GetModel()})
		if err != nil && status.Code(err) != codes.NotFound {
			return nil, err
		}
		previousWindow = int64(previous.GetModel().GetCapabilities().GetContextWindowTokens())
	}

	var retainTokens int64
	if trigger == agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE {
		threshold := min(window*compactionThresholdPct/100, budget-compactionHeadroomTokens)
		if previousWindow <= window && estimateContextTokens(request) < threshold {
			return result, nil
		}
		retainTokens = budget * compactionRetainPct / 100
	}
	interruptions := make(map[string]bool, len(request.GetInterruptionItemIds()))
	for _, id := range request.GetInterruptionItemIds() {
		interruptions[id] = true
	}
	cut := selectCompactionPrefix(items, retainTokens, interruptions)
	remaining := summaryBudget(items[cut:], request.GetSystemPrompt(), budget)
	if remaining <= 0 && retainTokens > 0 {
		// 超出尾部预算的完整条目仍应保留，至少留下最后一条真实消息。
		cut = selectCompactionPrefix(items, 0, interruptions)
		remaining = summaryBudget(items[cut:], request.GetSystemPrompt(), budget)
	}
	if cut == 0 {
		return result, nil
	}
	hasMessage := slices.ContainsFunc(items[:cut], func(item *commonv1.ConversationItem) bool {
		return item.GetMessage() != nil && !interruptions[item.GetId()]
	})
	shrinkSummary := trigger == agentsv1.CompactionTrigger_COMPACTION_TRIGGER_OVERFLOW ||
		(previousWindow > window && estimateContextTokens(request) > budget)
	if !hasMessage && (items[0].GetCompaction() == nil || !shrinkSummary) {
		return result, nil
	}
	if remaining <= 0 {
		return nil, errCompactionWindow
	}

	summaryModel, prompt := target, request.GetSystemPrompt()
	if answer.GetModel() != nil && !request.GetUseTargetModel() {
		if differentModel && previous == nil {
			previous, err = h.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: answer.GetModel()})
			if err != nil && status.Code(err) != codes.NotFound {
				return nil, err
			}
		}
		if !differentModel {
			prompt = answer.GetSystemPrompt()
		} else if previous.GetModel().GetIsEnabled() {
			summaryModel, prompt = previous, answer.GetSystemPrompt()
		}
	}
	limit := min(remaining, compactionHeadroomTokens, int64(summaryModel.GetModel().GetCapabilities().GetMaxOutputTokens()))
	sourceRef := summaryModel.GetModel().GetRef()
	sourceRemaining := int64(summaryModel.GetModel().GetCapabilities().GetContextWindowTokens()) -
		estimateSystemTokens(prompt) - estimateTextTokens(modelcontext.CompactionInstruction) - 2*tokenFramingOverhead
	// 只有待摘要前缀在 CompactContext 中把图片换成占位文本，保留区仍按原图预留。
	placeholderTokens := estimateTextTokens(compactionImageText)
	for _, item := range items[:cut] {
		if item.GetThinking() == nil || proto.Equal(item.GetModel(), sourceRef) {
			sourceRemaining -= estimateItemTokens(item, placeholderTokens)
		}
	}
	if sourceRemaining <= 0 {
		return nil, errCompactionSourceWindow
	}
	limit = min(limit, sourceRemaining)
	input := &commonv1.CompactionInput{
		Model: sourceRef, SystemPrompt: prompt,
		Instruction: modelcontext.CompactionInstruction, MaxOutputTokens: int32(limit),
	}
	for _, item := range items[:cut] {
		input.ItemIds = append(input.ItemIds, item.GetId())
	}
	active := activeToolStart(items)
	for i, item := range items[cut:] {
		if item.GetThinking() == nil || cut+i >= active {
			input.RetainedItemIds = append(input.RetainedItemIds, item.GetId())
		}
	}
	result.Input = input
	return result, nil
}

func (h *handler) CompactContext(request *agentsv1.CompactContextRequest, stream agentsv1.AgentService_CompactContextServer) error {
	plan, prefix := request.GetInput(), request.GetItems()
	if request.GetRunId() == "" || plan.GetModel().GetProviderId() == "" || plan.GetModel().GetModelId() == "" ||
		plan.GetInstruction() == "" || plan.GetMaxOutputTokens() <= 0 || len(prefix) == 0 || len(prefix) != len(plan.GetItemIds()) {
		return status.Error(codes.InvalidArgument, "生成摘要需要已持久化的压缩输入")
	}
	input := make([]*commonv1.ConversationItem, 0, len(prefix)+1)
	lastResult := toolResultPositions(prefix)
	for i, item := range prefix {
		if item.GetId() != plan.GetItemIds()[i] {
			return status.Error(codes.InvalidArgument, "摘要输入与已持久化的条目不一致")
		}
		// 只在摘要请求副本里替换未配对的调用和没有附件句柄的图片。
		if call := item.GetToolCall(); call != nil && lastResult[call.GetCallId()] <= i {
			message := &commonv1.MessageItem{
				Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
				Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{
					Text: &commonv1.TextContent{Text: "[工具调用：" + call.GetName() + "]"},
				}}},
			}
			item = &commonv1.ConversationItem{Id: item.GetId(), Status: item.GetStatus(), Content: &commonv1.ConversationItem_Message{Message: message}}
		} else if slices.ContainsFunc(compactionContent(item), func(part *commonv1.MessageContent) bool { return part.GetImage() != nil }) {
			item = proto.CloneOf(item)
			for _, part := range compactionContent(item) {
				if part.GetImage() != nil {
					part.Content = &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: compactionImageText}}
				}
			}
		}
		input = append(input, item)
	}
	input = append(input, &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{
		Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_USER,
			Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{
				Text: &commonv1.TextContent{Text: plan.GetInstruction()},
			}}},
		},
	}})
	upstream, err := h.models.Chat(stream.Context(), &modelsv1.ChatRequest{
		Model: plan.GetModel(), Items: input, SystemPrompt: plan.GetSystemPrompt(),
		MaxOutputTokens: plan.GetMaxOutputTokens(), Purpose: modelsv1.ChatPurpose_CHAT_PURPOSE_COMPACTION, NewUserItemId: "",
	})
	if err != nil {
		return err
	}
	return receiveSummary(request.GetRunId(), plan, upstream, stream)
}

func receiveSummary(runID string, plan *commonv1.CompactionInput, upstream modelsv1.ModelService_ChatClient,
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
		if estimateTextTokens(text) > int64(plan.GetMaxOutputTokens()) {
			return errCompactionWindow
		}
		item := &commonv1.CompactionItem{Summary: text, RetainedItemIds: plan.GetRetainedItemIds()}
		return stream.Send(&agentsv1.CompactContextResponse{Event: &commonv1.RunEvent{
			RunId: runID, Event: &commonv1.RunEvent_ContextCompacted{ContextCompacted: item},
		}})
	}
}
