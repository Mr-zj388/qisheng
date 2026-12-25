package conversations

import (
	"context"
	"errors"
	"time"

	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"google.golang.org/protobuf/proto"
)

const (
	archiveIndexAttempts   = 3
	archiveIndexRetryDelay = 500 * time.Millisecond
)

// scheduleIndex 在会话锁内登记唯一的索引任务。
func (s *service) scheduleIndex(current *session) {
	if current.indexing {
		return
	}
	current.indexing = true
	id := current.state.GetMetadata().GetId()
	s.indexWrites.Go(func() {
		if err := s.flushIndex(current, true); err != nil {
			s.logger.Error("会话索引更新失败", "conversation_id", id, "error", err)
		}
	})
}

// flushIndex 由每会话唯一的索引任务调用。SQLite 写入期间不持有会话锁。
// 一个事务可以合并连续的日志更新，索引序号只在事务提交后推进。
func (s *service) flushIndex(current *session, retryArchive bool) error {
	// 与显式切换分支的事务互斥，旧索引快照不能覆盖用户的新选择。
	current.indexMu.Lock()
	defer current.indexMu.Unlock()
	ctx := context.WithoutCancel(s.ctx)
	archiveFailures := 0
	for {
		current.mu.Lock()
		if current.indexedSequence == current.sequence && current.indexedListEntry.deletedAt == current.state.GetDeletedAt() {
			current.indexing = false
			current.mu.Unlock()
			return nil
		}
		state := proto.CloneOf(current.state)
		sequence, runs := current.sequence, current.pendingIndex
		listEventCount := len(current.pendingListEvents)
		current.pendingIndex = nil
		current.mu.Unlock()

		err := updateIndex(ctx, s.db, state, sequence, runs, nil)
		current.mu.Lock()
		if err == nil {
			archiveFailures = 0
			current.indexedSequence = sequence
			s.publishIndexedListChanges(current, state, listEventCount)
			current.mu.Unlock()
			continue
		}
		// 保留未提交的状态。期间已到达的更新优先于旧快照。
		if runs == nil {
			runs = current.pendingIndex
		} else {
			for id, status := range current.pendingIndex {
				runs[id] = status
			}
		}
		current.pendingIndex = runs
		if retryArchive && current.indexedListEntry.deletedAt != current.state.GetDeletedAt() {
			archiveFailures++
			if archiveFailures == archiveIndexAttempts || s.ctx.Err() != nil {
				if s.ctx.Err() == nil {
					s.listEvents.publish(&conversationsv1.ConversationListEvent{
						Type:           conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_INDEX_SYNC_FAILED,
						ConversationId: current.state.GetMetadata().GetId(),
					})
				}
				current.indexing = false
				current.mu.Unlock()
				return err
			}
			current.mu.Unlock()
			s.logger.Warn("归档索引更新失败，准备重试", "conversation_id", state.GetMetadata().GetId(), "attempt", archiveFailures, "error", err)
			timer := time.NewTimer(time.Duration(archiveFailures) * archiveIndexRetryDelay)
			select {
			case <-timer.C:
				continue
			case <-s.ctx.Done():
				timer.Stop()
				current.mu.Lock()
				current.indexing = false
				current.mu.Unlock()
				return err
			}
		}
		newer := current.sequence != sequence || current.state.GetDeletedAt() != state.GetDeletedAt()
		current.indexing = newer
		current.mu.Unlock()
		if !newer {
			return err
		}
	}
}

func (s *service) stop() error {
	// 内核先停止接受请求并等已接收的 RPC 退出。后台运行也可能还有最后的日志和索引写入。
	s.runs.Wait()
	s.titles.Wait()
	s.indexWrites.Wait()
	var stopErr error
	for _, current := range s.sessions {
		if err := s.flushIndex(current, false); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
	}
	if s.files != nil {
		if err := s.files.Close(); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
	}
	return stopErr
}
