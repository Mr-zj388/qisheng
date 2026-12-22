package conversations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var errNothingToCompact = errs.New("CONVERSATION_NOTHING_TO_COMPACT", http.StatusConflict, codes.FailedPrecondition,
	"当前分支没有可压缩的较早内容")

type branchContext struct {
	items           []*commonv1.ConversationItem
	interruptionIDs []string
	lastAnswer      *commonv1.RunStarted
	lastUsage       *commonv1.TokenUsage
	inputCount      int32
}

type compactionPosition struct {
	id       string
	sequence int64
	retained []journalEntry
}

func contextRecordItemID(record *conversationsv1.ConversationEvent) string {
	if item := record.GetQuestion().GetItem(); item != nil {
		return item.GetId()
	}
	if item := record.GetRun().GetItemCompleted(); item != nil {
		return item.GetId()
	}
	if isContextInterruption(record.GetRun().GetRunFinished()) {
		return record.GetId()
	}
	return ""
}

func isContextAnswer(item *commonv1.ConversationItem) bool {
	return item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT &&
		item.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR
}

func isContextInterruption(finished *commonv1.RunFinished) bool {
	return !finished.GetIsCompaction() && canContinue(finished.GetStatus())
}

func (c *session) retainedJournalEntries(parent string, ids []string) []journalEntry {
	keep := make(map[string]bool, len(ids))
	for _, id := range ids {
		keep[id] = true
	}
	retained := make([]journalEntry, 0, len(ids))
	for id := parent; id != "" && len(keep) != 0; {
		node := c.nodes[id]
		if keep[node.contextItemID] {
			retained = append(retained, journalEntry{id: id, journalPosition: node.position})
			delete(keep, node.contextItemID)
		}
		id = node.parent
	}
	slices.Reverse(retained)
	return retained
}

// 只沿当前分支回放。每次尝试的输入边界取自已落盘的开始、重试或压缩事件，
// 这样上游回报的输入用量不会与该次尝试产生的回答重复计量。
func (s *service) readBranchContext(ctx context.Context, current *session) (branchContext, error) {
	branch := current.selectedBranch()
	result := branchContext{lastAnswer: branch.lastAnswer}
	var usage *commonv1.TokenUsage
	var inputCount int32
	checkpoint := branch.compaction
	visit := func(record *conversationsv1.ConversationEvent) {
		run := record.GetRun()
		result.items = appendContext(result.items, record)
		if isContextInterruption(run.GetRunFinished()) {
			result.interruptionIDs = append(result.interruptionIDs, record.GetId())
		}
		if checkpoint != nil && record.GetSequence() < checkpoint.sequence {
			return
		}
		switch {
		case run.GetRunStarted() != nil && !run.GetRunStarted().GetIsCompaction():
			inputCount, usage = int32(len(result.items)), nil
		case run.GetRetryScheduled() != nil || run.GetContextCompacted() != nil:
			inputCount, usage = int32(len(result.items)), nil
			if run.GetContextCompacted() != nil {
				result.lastUsage, result.inputCount = nil, 0
			}
		case run.GetUsage() != nil:
			usage = run.GetUsage()
		case run.GetRunFinished() != nil && record.GetRunId() == branch.lastAnswerRunID:
			result.lastUsage, result.inputCount = usage, inputCount
		}
	}
	if checkpoint == nil {
		err := s.readBranch(ctx, current, visit)
		return result, err
	}
	var tail []journalEntry
	for id := current.state.GetBranchLeafEventId(); ; {
		node, found := current.nodes[id]
		if !found || node.damaged {
			return branchContext{}, errBranchDamaged
		}
		tail = append(tail, journalEntry{id: id, journalPosition: node.position})
		if id == checkpoint.id {
			break
		}
		id = node.parent
	}
	slices.Reverse(tail)
	err := readJournalEntries(ctx, current.path, slices.Concat(checkpoint.retained, tail), visit)
	return result, err
}

func compactionItem(record *conversationsv1.ConversationEvent) *commonv1.ConversationItem {
	return &commonv1.ConversationItem{
		Id: record.GetId(), Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
		Content: &commonv1.ConversationItem_Compaction{Compaction: record.GetRun().GetContextCompacted()},
	}
}

func applyCompaction(items []*commonv1.ConversationItem, record *conversationsv1.ConversationEvent) []*commonv1.ConversationItem {
	ids := record.GetRun().GetContextCompacted().GetRetainedItemIds()
	retained := make([]*commonv1.ConversationItem, 1, len(ids)+1)
	retained[0] = compactionItem(record)
	keep := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		keep[id] = struct{}{}
	}
	for _, item := range items {
		if _, ok := keep[item.GetId()]; !ok {
			continue
		}
		// 活跃工具批次须保留签名与提供方调用 ID。旧对话原文仍清除专有数据。
		if item.GetProviderData() != nil && item.GetThinking() == nil && item.GetToolCall() == nil && item.GetToolResult() == nil {
			item = proto.CloneOf(item)
			item.ProviderData = nil
		}
		retained = append(retained, item)
	}
	return retained
}

func (s *service) generateCompaction(ctx context.Context, current *session, runID string,
	request *agentsv1.PlanCompactionRequest) (*commonv1.RunEvent, error) {
	for {
		response, err := s.agents.PlanCompaction(ctx, request)
		if err != nil || response.GetInput() == nil {
			return nil, err
		}
		input := response.GetInput()
		count := len(input.GetItemIds())
		if count == 0 || count > len(request.GetItems()) {
			return nil, errors.New("智能体返回了无效的压缩范围")
		}
		current.lockWrite()
		err = ctx.Err()
		if err == nil {
			err = s.append(current, runRecord("compaction_requested", &commonv1.RunEvent{
				RunId: runID, Event: &commonv1.RunEvent_CompactionRequested{CompactionRequested: input},
			}), false)
		}
		current.unlockWrite()
		if err != nil {
			return nil, err
		}
		event, err := s.executeCompaction(ctx, &agentsv1.CompactContextRequest{RunId: runID, Items: request.GetItems()[:count], Input: input})
		failure, _ := errs.FromGRPC(err)
		missing := status.Code(err) == codes.NotFound || (failure != nil && failure.Code == commonv1.ModelErrorCode_MODEL_NOT_FOUND.String())
		if !missing || request.GetUseTargetModel() || proto.Equal(input.GetModel(), request.GetModel()) {
			return event, err
		}
		request.UseTargetModel = true
	}
}

func (s *service) executeCompaction(ctx context.Context, request *agentsv1.CompactContextRequest) (*commonv1.RunEvent, error) {
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := s.agents.CompactContext(streamCtx, request)
	if err != nil {
		return nil, err
	}
	response, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	event := response.GetEvent()
	if event.GetRunId() != request.GetRunId() || event.GetContextCompacted().GetSummary() == "" {
		return nil, errors.New("智能体返回了无效的压缩快照")
	}
	return event, nil
}

func (s *service) compact(ctx context.Context, current *session, request *conversationsv1.CompactRequest) (string, error) {
	current.lockWrite()
	defer current.unlockWrite()
	if current.state.GetDeletedAt() != "" {
		return "", errNotFound
	}
	if revision := request.GetViewRevision(); revision != "" && revision != current.viewRevision {
		return "", errViewChanged
	}
	if current.activeRun != nil || current.paused != 0 {
		return "", errRunActive
	}
	if current.selectedBranch().damaged {
		return "", errBranchDamaged
	}
	if err := s.requireSettledTools(ctx, current); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("生成压缩运行 ID: %w", err)
	}
	agent, err := s.agents.GetDefaultAgent(ctx, &agentsv1.GetDefaultAgentRequest{})
	if err != nil {
		return "", err
	}
	mode, err := s.approvalMode(ctx, current.approvalMode, agent.GetAgent())
	if err != nil {
		return "", err
	}
	run := &activeRun{id: id.String(), model: current.model, isCompaction: true}
	start := &commonv1.RunEvent{RunId: run.id, Event: &commonv1.RunEvent_RunStarted{
		RunStarted: &commonv1.RunStarted{IsCompaction: true, ApprovalMode: mode, Requester: sdk.Requester(ctx)},
	}}
	if err := s.append(current, runRecord("run_started", start), false); err != nil {
		return "", err
	}
	s.launchRun(ctx, current, run, s.runManualCompaction)
	return run.id, nil
}

func (s *service) runManualCompaction(ctx context.Context, current *session, run *activeRun) error {
	current.mu.Lock()
	projection, err := s.readBranchContext(ctx, current)
	prompt := current.selectedBranch().systemPrompt
	current.mu.Unlock()
	if err != nil {
		return s.finishRun(ctx, current, run, nil, nil, err)
	}
	if len(projection.items) < 2 {
		return s.finishRun(ctx, current, run, nil, nil, errNothingToCompact)
	}
	model, err := s.conversationModel(ctx, run.model)
	if err != nil {
		return s.finishRun(ctx, current, run, nil, nil, err)
	}
	if model == nil {
		return s.finishRun(ctx, current, run, nil, nil, errUnavailableModel)
	}
	request := &agentsv1.PlanCompactionRequest{
		Model: model.GetRef(), Items: projection.items, LastAnswer: projection.lastAnswer,
		Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL, InterruptionItemIds: projection.interruptionIDs,
	}
	if prompt != nil {
		request.SystemPrompt = *prompt
	}
	event, err := s.generateCompaction(ctx, current, run.id, request)
	if err == nil && event == nil {
		err = errNothingToCompact
	}
	if err != nil {
		return s.finishRun(ctx, current, run, nil, nil, err)
	}
	if _, err := s.saveCompaction(ctx, current, run, event, false); err != nil {
		return err
	}
	return s.finishRun(ctx, current, run, nil, &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}, nil)
}

func (s *service) saveCompaction(ctx context.Context, current *session, run *activeRun, event *commonv1.RunEvent, invalidate bool) (bool, error) {
	current.lockWrite()
	defer current.unlockWrite()
	if ctx.Err() != nil {
		return false, nil
	}
	if invalidate {
		if err := s.invalidatePending(current, run); err != nil {
			return false, err
		}
	}
	return true, s.append(current, runRecord("context_compacted", event), false)
}
