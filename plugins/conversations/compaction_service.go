package conversations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

var errNothingToCompact = errs.New("CONVERSATION_NOTHING_TO_COMPACT", http.StatusConflict, codes.FailedPrecondition,
	"当前分支没有可压缩的较早内容")

type branchContext struct {
	items      []*commonv1.ConversationItem
	lastAnswer *commonv1.RunStarted
	lastUsage  *commonv1.TokenUsage
	inputCount int32
}

type compactionPosition struct {
	sequence int64
	retained map[string]struct{}
}

// 只沿当前分支回放。每次尝试的输入边界取自已落盘的开始、重试或压缩事件，
// 这样上游回报的输入用量不会与该次尝试产生的回答重复计量。
func (s *service) readBranchContext(ctx context.Context, current *session) (branchContext, error) {
	var result branchContext
	var started *commonv1.RunStarted
	var usage *commonv1.TokenUsage
	var inputCount int32
	var answered bool
	checkpoint := current.selectedBranch().compaction
	err := s.readBranch(ctx, current, func(record *conversationsv1.ConversationEvent) {
		run := record.GetRun()
		if checkpoint == nil || record.GetSequence() >= checkpoint.sequence {
			result.items = appendContext(result.items, record)
		} else {
			// 在最近的快照之前，只取快照引用的原文和中断标记。
			itemID := record.GetId()
			if item := record.GetQuestion().GetItem(); item != nil {
				itemID = item.GetId()
			} else if item := run.GetItemCompleted(); item != nil {
				itemID = item.GetId()
			}
			if _, retained := checkpoint.retained[itemID]; retained {
				result.items = appendContext(result.items, record)
			}
		}
		switch {
		case run.GetRunStarted() != nil && !run.GetRunStarted().GetIsCompaction():
			started, usage, answered = run.GetRunStarted(), nil, false
			inputCount = int32(len(result.items))
		case run.GetRetryScheduled() != nil || run.GetContextCompacted() != nil:
			inputCount, usage, answered = int32(len(result.items)), nil, false
			if run.GetContextCompacted() != nil {
				result.lastUsage, result.inputCount = nil, 0
			}
		case run.GetItemCompleted().GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT &&
			run.GetItemCompleted().GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR:
			answered = true
		case run.GetUsage() != nil:
			usage = run.GetUsage()
		case run.GetRunFinished() != nil && !run.GetRunFinished().GetIsCompaction() && answered && started != nil:
			result.lastAnswer, result.lastUsage, result.inputCount = started, usage, inputCount
		}
	})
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
		if _, ok := keep[item.GetId()]; !ok || item.GetThinking() != nil {
			continue
		}
		// 快照中的原文来自旧条目，专有数据和思考到压缩点为止。
		if item.GetProviderData() != nil {
			item = proto.CloneOf(item)
			item.ProviderData = nil
		}
		retained = append(retained, item)
	}
	return retained
}

func (s *service) generateCompaction(ctx context.Context, request *agentsv1.CompactContextRequest) (*commonv1.RunEvent, error) {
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
	current.mu.Lock()
	defer current.mu.Unlock()
	if revision := request.GetViewRevision(); revision != "" && revision != current.viewRevision {
		return "", errViewChanged
	}
	if current.activeRun != nil {
		return "", errRunActive
	}
	if current.selectedBranch().damaged {
		return "", errBranchDamaged
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("生成压缩运行 ID: %w", err)
	}
	run := &activeRun{id: id.String(), model: current.model, isCompaction: true}
	start := &commonv1.RunEvent{RunId: run.id, Event: &commonv1.RunEvent_RunStarted{
		RunStarted: &commonv1.RunStarted{IsCompaction: true},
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
	ref := projection.lastAnswer.GetModel()
	if ref == nil {
		model, err := s.conversationModel(ctx, run.model)
		if err != nil {
			return s.finishRun(ctx, current, run, nil, nil, err)
		}
		if model == nil {
			return s.finishRun(ctx, current, run, nil, nil, errUnavailableModel)
		}
		ref = model.GetRef()
	}
	request := &agentsv1.CompactContextRequest{
		RunId: run.id, Model: ref, Items: projection.items, LastAnswer: projection.lastAnswer,
		Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL,
	}
	if prompt != nil {
		request.SystemPrompt = *prompt
	}
	event, err := s.generateCompaction(ctx, request)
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
	current.mu.Lock()
	defer current.mu.Unlock()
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
