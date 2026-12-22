package conversations

import (
	"context"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
)

// 每个会话只会为当前运行写检查点。回放时同时记录已经落盘或作废的条目，
// 以便在最后一个检查点之后或恢复途中再次崩溃时跳过它们。
type interruptedRun struct {
	id           string
	settled      map[string]bool
	isCompaction bool
}

func (run *interruptedRun) apply(record *conversationsv1.ConversationEvent) {
	switch {
	// 挂起和续跑属于同一运行。保留审批前已完成的条目，避免旧检查点再次补写。
	case record.GetRunResumed() != nil || record.GetQuestion() != nil || record.GetRegeneration() != nil || record.GetRun().GetRunStarted() != nil:
		if run.id != record.GetRunId() {
			*run = interruptedRun{id: record.GetRunId(), settled: make(map[string]bool),
				isCompaction: record.GetRun().GetRunStarted().GetIsCompaction()}
		}
	case run.id == "" || run.id != record.GetRunId():
		return
	case record.GetRun().GetRunFinished() != nil:
		*run = interruptedRun{}
	case record.GetRun().GetItemCompleted() != nil:
		run.settled[record.GetRun().GetItemCompleted().GetId()] = true
	case record.GetRun().GetItemInvalidated() != nil:
		run.settled[record.GetRun().GetItemInvalidated().GetItemId()] = true
	}
}

func (s *service) recoverRun(ctx context.Context, current *session, run interruptedRun) error {
	items, err := findCheckpoint(ctx, s.db, run.id)
	if err != nil {
		return err
	}
	for _, item := range items {
		if run.settled[item.GetId()] {
			continue
		}
		record := incompleteItem(run.id, item, commonv1.IncompleteReason_INCOMPLETE_REASON_PROCESS_INTERRUPTED)
		if err := s.appendJournal(current, record, false); err != nil {
			return err
		}
	}
	if err := s.markUnknown(current, run.id, true); err != nil {
		return err
	}
	return s.appendJournal(current, finishedRun(run.id, &commonv1.RunFinished{
		Status: commonv1.RunStatus_RUN_STATUS_INTERRUPTED, IsCompaction: run.isCompaction,
	}), false)
}
