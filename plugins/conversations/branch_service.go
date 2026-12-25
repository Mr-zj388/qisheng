package conversations

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

// 分支节点缓存父链、运行状态和待生成标题时需要的首问。
type branchNode struct {
	parent          string
	sequence        int64
	runID           string
	lastRun         *commonv1.RunFinished
	systemPrompt    *string
	firstQuestion   *conversationsv1.ConversationEvent
	damaged         bool
	unlinked        bool
	compactionError *commonv1.RunError
	compaction      *compactionPosition
	position        journalPosition
	contextItemID   string
	started         *commonv1.RunStarted
	hasAnswer       bool
	lastAnswer      *commonv1.RunStarted
	lastAnswerRunID string
}

func (c *session) applyBranch(record *conversationsv1.ConversationEvent, sequenceGap bool, position journalPosition) {
	if c.nodes == nil {
		c.nodes = make(map[string]branchNode)
		c.leaves = make(map[string]int64)
	}
	parent, id := record.GetParentId(), record.GetId()
	node, found := c.nodes[parent]
	if !found && record.GetMetadata() == nil {
		previousID := c.state.GetBranchLeafEventId()
		previous := c.nodes[previousID]
		// 运行 ID 不会跨分支。同一运行的相邻有效记录可以接回父链，缺失的正文仍无法补回。
		if parent != "" && sequenceGap && previous.runID != "" && previous.runID == record.GetRunId() {
			parent, node = previousID, previous
		} else {
			node.unlinked = true
		}
		node.damaged = true
	}
	node.parent, node.sequence = parent, record.GetSequence()
	node.runID = record.GetRunId()
	// 自动标题取首次完成运行所在分支的首问，避免把旁支提问带给当前模型。
	if c.firstCompleted || c.state.GetTitle() != "" {
		node.firstQuestion = nil
	} else if question := record.GetQuestion(); question != nil && node.firstQuestion == nil &&
		question.GetType() != conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE {
		node.firstQuestion = record
	}
	node.position, node.contextItemID = position, contextRecordItemID(record)
	run := record.GetRun()
	switch {
	case record.GetQuestion() != nil || record.GetRegeneration() != nil:
		node.lastRun = nil
		node.compactionError = nil
		node.started, node.hasAnswer = nil, false
	case record.GetRunResumed() != nil:
		node.lastRun = nil
	case run.GetRunFinished() != nil:
		if finished := run.GetRunFinished(); finished.GetIsCompaction() {
			node.compactionError = finished.GetError()
		} else {
			node.lastRun = finished
			if node.hasAnswer && node.started != nil {
				node.lastAnswer, node.lastAnswerRunID = node.started, record.GetRunId()
			}
		}
	case run.GetRunStarted() != nil:
		started := run.GetRunStarted()
		if started.GetIsCompaction() {
			node.compactionError = nil
		} else {
			node.started, node.hasAnswer = started, false
			if started.GetAgentId() != "" {
				// 运行快照也为曳光弹写出的会话日志提供基线。
				node.systemPrompt = new(started.GetSystemPrompt())
			}
		}
	case record.GetSystemPromptChanged() != nil:
		node.systemPrompt = new(record.GetSystemPromptChanged().GetSystemPrompt())
	case run.GetRetryScheduled() != nil:
		node.hasAnswer = false
	case isContextAnswer(run.GetItemCompleted()):
		node.hasAnswer = true
	case run.GetContextCompacted() != nil:
		node.hasAnswer = false
		ids := run.GetContextCompacted().GetRetainedItemIds()
		retained := c.retainedJournalEntries(parent, ids)
		node.compaction = &compactionPosition{
			id: id, sequence: node.sequence, retained: retained,
		}
		node.damaged = node.damaged || len(retained) != len(ids)
	}
	order, extendsLeaf := c.leaves[parent]
	if extendsLeaf {
		delete(c.leaves, parent)
	} else {
		order = record.GetSequence()
	}
	c.leaves[id] = order
	c.nodes[id] = node
	c.state.BranchLeafEventId = id
}

func (c *session) selectedBranch() branchNode {
	return c.nodes[c.state.GetBranchLeafEventId()]
}

func (s *service) readBranch(ctx context.Context, current *session, visit func(*conversationsv1.ConversationEvent)) error {
	ancestors := make(map[string]struct{})
	for id := current.state.GetBranchLeafEventId(); id != ""; {
		node, found := current.nodes[id]
		if _, seen := ancestors[id]; !found || seen || node.unlinked {
			return errBranchDamaged
		}
		ancestors[id] = struct{}{}
		id = node.parent
	}
	err := readJournal(ctx, current.path, current.sequence, s.warnJournalLine(current.path), func(record *conversationsv1.ConversationEvent, _ journalPosition) error {
		if _, visible := ancestors[record.GetId()]; visible {
			delete(ancestors, record.GetId())
			visit(record)
		}
		return nil
	})
	if err == nil && len(ancestors) != 0 {
		return errBranchDamaged
	}
	return err
}

func (c *session) branchNavigation() *conversationsv1.BranchNavigation {
	leaves := make([]string, 0, len(c.leaves))
	for id := range c.leaves {
		leaves = append(leaves, id)
	}
	slices.SortFunc(leaves, func(a, b string) int { return cmp.Compare(c.leaves[a], c.leaves[b]) })
	position := slices.Index(leaves, c.state.GetBranchLeafEventId())
	result := &conversationsv1.BranchNavigation{Position: int32(position + 1), Total: int32(len(leaves))}
	if position > 0 {
		result.PreviousLeafEventId = leaves[position-1]
	}
	if position+1 < len(leaves) {
		result.NextLeafEventId = leaves[position+1]
	}
	return result
}

func (s *service) switchBranch(ctx context.Context, current *session, request *conversationsv1.SwitchBranchRequest) error {
	current.indexMu.Lock()
	defer current.indexMu.Unlock()
	current.lockWrite()
	defer current.unlockWrite()
	if current.state.GetDeletedAt() != "" {
		return errNotFound
	}
	if revision := request.GetViewRevision(); revision != "" && revision != current.viewRevision {
		return errViewChanged
	}
	leaf := request.GetLeafEventId()
	if _, ok := current.leaves[leaf]; !ok {
		return errBranchNotFound
	}
	if current.nodes[leaf].unlinked {
		return errBranchDamaged
	}
	if leaf == current.state.GetBranchLeafEventId() {
		return nil
	}
	if current.activeRun != nil || current.paused != 0 {
		return errRunActive
	}
	revision, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("生成会话视图修订号: %w", err)
	}
	state := proto.CloneOf(current.state)
	state.BranchLeafEventId = leaf
	if err := updateIndex(ctx, s.db, state, current.sequence, current.pendingIndex); err != nil {
		return err
	}
	current.state = state
	current.indexedSequence = current.sequence
	current.pendingIndex = nil
	s.publishIndexedListChanges(current, state, len(current.pendingListEvents))
	current.changeView(revision.String())
	return nil
}

func (s *service) forkParent(ctx context.Context, current *session, input runInput) (string, error) {
	var parent, questionID string
	err := s.readBranch(ctx, current, func(record *conversationsv1.ConversationEvent) {
		if question := record.GetQuestion(); question != nil {
			questionID = record.GetId()
			if !input.regenerate && question.GetType() != conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE &&
				question.GetItem().GetId() == input.itemID {
				parent = record.GetParentId()
			}
		}
		if input.regenerate {
			run := record.GetRun()
			item := run.GetItemCompleted()
			if input.targetRunID != "" {
				finished := run.GetRunFinished()
				if record.GetRunId() == input.targetRunID && !finished.GetIsCompaction() && canContinue(finished.GetStatus()) {
					parent = questionID
				}
			} else if item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT && item.GetId() == input.itemID {
				parent = questionID
			}
		}
	})
	if err != nil {
		return "", err
	}
	if parent == "" {
		return "", errBranchItemNotFound
	}
	return parent, nil
}
