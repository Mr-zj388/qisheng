package conversations

import (
	"context"
	"errors"
	"slices"

	"google.golang.org/protobuf/proto"
)

// flushIndex 由每会话唯一的索引任务调用。SQLite 写入期间不持有会话锁。
// 一个事务可以合并连续的日志更新，索引序号只在事务提交后推进。
func (s *service) flushIndex(current *session) error {
	ctx := context.WithoutCancel(s.ctx)
	for {
		current.mu.Lock()
		if current.indexedSequence == current.sequence {
			current.indexing = false
			current.mu.Unlock()
			return nil
		}
		state := proto.CloneOf(current.state)
		sequence, runs := current.sequence, current.pendingIndex
		listEventCount := len(current.pendingListEvents)
		current.pendingIndex = nil
		current.mu.Unlock()

		err := updateIndex(ctx, s.db, state, sequence, runs)
		current.mu.Lock()
		if err == nil {
			current.indexedSequence = sequence
			s.listEvents.publish(current.pendingListEvents[:listEventCount]...)
			current.pendingListEvents = slices.Delete(current.pendingListEvents, 0, listEventCount)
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
		newer := current.sequence != sequence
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
	s.indexWrites.Wait()
	var stopErr error
	for _, current := range s.sessions {
		if err := s.flushIndex(current); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
	}
	return stopErr
}
