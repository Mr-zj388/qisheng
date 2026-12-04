package conversations

import (
	"slices"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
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

// replayEvents 与订阅登记共用会话锁，补发和实时推送之间不会漏事件。
func (s *service) replayEvents(current *session, cursor eventCursor, hasCursor, resume bool) ([]sessionEvent, error) {
	if cursor.sequence > current.sequence {
		return nil, errInvalidEventCursor
	}
	var replay []sessionEvent
	if hasCursor && cursor.sequence < current.sequence {
		err := s.readSession(current, func(record *conversationsv1.ConversationEvent) {
			if record.GetSequence() > cursor.sequence {
				replay = append(replay, sessionEvent{cursor: eventCursor{sequence: record.GetSequence()}, record: record})
			}
		})
		if err != nil {
			return nil, err
		}
	}
	if run := current.activeRun; run != nil {
		expired := run.buffer.droppedThrough.compare(cursor) > 0
		// 只收到日志补发就再次断开时，持久游标无法确认前面的增量已到达。
		needsSnapshot := cursor.chunk == 0 && run.firstSequence != 0 && run.firstSequence < cursor.sequence
		if resume && !expired && !needsSnapshot {
			replay = append(replay, run.buffer.after(cursor)...)
			slices.SortFunc(replay, func(a, b sessionEvent) int { return a.cursor.compare(b.cursor) })
		} else if run.cursor.chunk != 0 {
			position := eventCursor{sequence: current.sequence}
			if run.cursor.sequence == current.sequence {
				position = run.cursor
			}
			replay = append(replay, sessionEvent{cursor: position, record: &conversationsv1.ConversationEvent{
				Type: "items_snapshot", Sequence: position.sequence, RunId: run.id,
				Content: &conversationsv1.ConversationEvent_ItemsSnapshot{ItemsSnapshot: &conversationsv1.ItemsSnapshot{
					Items: run.output.snapshots(), ActiveRetry: run.retry,
				}},
			}})
		}
	}
	if current.storageFailure != nil {
		replay = append(replay, sessionEvent{record: current.storageFailure})
	}
	return replay, nil
}
