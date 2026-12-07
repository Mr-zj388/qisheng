package conversations

import (
	"context"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
)

const subscriberCapacity = 128

// eventSubscribers 由所属会话或全局流的锁保护。
type eventSubscribers[T any] map[chan T]struct{}

func (subscribers *eventSubscribers[T]) subscribe() chan T {
	if *subscribers == nil {
		*subscribers = make(eventSubscribers[T])
	}
	events := make(chan T, subscriberCapacity)
	(*subscribers)[events] = struct{}{}
	return events
}

func (subscribers eventSubscribers[T]) publish(event T) {
	for subscriber := range subscribers {
		select {
		case subscriber <- event:
		default:
			// 慢客户端自行重连，运行写入和其他订阅继续。
			delete(subscribers, subscriber)
			close(subscriber)
		}
	}
}

func (c *session) changeView(revision string) {
	c.viewRevision = revision
	c.subscribers.publish(sessionEvent{view: &conversationsv1.ConversationViewChanged{ViewRevision: revision}})
}

func (c *session) publishTransient(run *activeRun, kind string, event *commonv1.RunEvent) {
	record := runRecord(kind, event)
	record.Version = logVersion
	record.At = time.Now().UTC().Format(logTimeFormat)
	record.Sequence = c.sequence
	record.ParentId = c.state.GetBranchLeafEventId()
	if run.firstSequence == 0 {
		run.firstSequence = c.sequence
	}
	run.cursor = eventCursor{sequence: c.sequence, chunk: run.cursor.chunk + 1}
	frame := sessionEvent{cursor: run.cursor, record: record}
	run.buffer.add(frame)
	c.subscribers.publish(frame)
}

type sessionReplay struct {
	session *session
	after   int64
	through int64
	pending []sessionEvent
}

// captureReplay 与订阅登记共用会话锁，只固定日志边界和内存中的事件。
func (current *session) captureReplay(cursor eventCursor, hasCursor, resume bool) sessionReplay {
	replay := sessionReplay{}
	if hasCursor && cursor.sequence < current.sequence {
		replay.session, replay.after, replay.through = current, cursor.sequence, current.sequence
	}
	if run := current.activeRun; run != nil {
		expired := run.buffer.droppedThrough.compare(cursor) > 0
		// 只收到日志补发就再次断开时，持久游标无法确认前面的增量已到达。
		needsSnapshot := cursor.chunk == 0 && run.firstSequence != 0 && run.firstSequence < cursor.sequence
		if resume && !expired && !needsSnapshot {
			replay.pending = run.buffer.after(cursor)
		} else if run.cursor.chunk != 0 {
			position := eventCursor{sequence: current.sequence}
			if run.cursor.sequence == current.sequence {
				position = run.cursor
			}
			replay.pending = append(replay.pending, sessionEvent{cursor: position, record: &conversationsv1.ConversationEvent{
				Type: "items_snapshot", Sequence: position.sequence, RunId: run.id,
				Content: &conversationsv1.ConversationEvent_ItemsSnapshot{ItemsSnapshot: &conversationsv1.ItemsSnapshot{
					Items: run.output.snapshots(), ActiveRetry: run.retry,
				}},
			}})
		}
	}
	if current.storageFailure != nil {
		replay.pending = append(replay.pending, sessionEvent{record: current.storageFailure})
	}
	return replay
}

// writeReplay 在锁外按游标归并日志和缓冲区，逐条发送，无需持有整份历史。
func (s *service) writeReplay(ctx context.Context, replay sessionReplay, write func(sessionEvent) error) error {
	pending := replay.pending
	if replay.through != 0 {
		replay.session.mu.Lock()
		path := replay.session.path
		file, err := openJournal(path)
		replay.session.mu.Unlock()
		if err != nil {
			return err
		}
		err = scanJournal(ctx, file, replay.through, s.warnJournalLine(path), func(record *conversationsv1.ConversationEvent, _ journalPosition) error {
			if record.GetSequence() <= replay.after {
				return nil
			}
			cursor := eventCursor{sequence: record.GetSequence()}
			for len(pending) != 0 && pending[0].cursor.sequence != 0 && pending[0].cursor.compare(cursor) < 0 {
				if err := write(pending[0]); err != nil {
					return err
				}
				pending = pending[1:]
			}
			return write(sessionEvent{cursor: cursor, record: record})
		})
		if err != nil {
			return err
		}
	}
	for _, event := range pending {
		if err := write(event); err != nil {
			return err
		}
	}
	return nil
}
