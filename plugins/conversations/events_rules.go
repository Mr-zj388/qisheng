package conversations

import (
	"cmp"
	"strconv"
	"strings"

	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"google.golang.org/protobuf/proto"
)

const (
	maxBufferedEvents = 8192
	maxBufferedBytes  = 4 << 20
)

type eventCursor struct {
	sequence int64
	chunk    int64
}

func parseEventCursor(value string) (eventCursor, error) {
	base, suffix, hasChunk := strings.Cut(value, ".")
	sequence, err := strconv.ParseInt(base, 10, 64)
	if err != nil || sequence < 0 {
		return eventCursor{}, errInvalidEventCursor
	}
	cursor := eventCursor{sequence: sequence}
	if hasChunk {
		chunk, err := strconv.ParseInt(suffix, 10, 64)
		if err != nil || chunk <= 0 || sequence == 0 {
			return eventCursor{}, errInvalidEventCursor
		}
		cursor.chunk = chunk
	}
	if cursor.String() != value {
		return eventCursor{}, errInvalidEventCursor
	}
	return cursor, nil
}

func (c eventCursor) String() string {
	base := strconv.FormatInt(c.sequence, 10)
	if c.chunk == 0 {
		return base
	}
	return base + "." + strconv.FormatInt(c.chunk, 10)
}

func (c eventCursor) compare(other eventCursor) int {
	if order := cmp.Compare(c.sequence, other.sequence); order != 0 {
		return order
	}
	return cmp.Compare(c.chunk, other.chunk)
}

type sessionEvent struct {
	cursor eventCursor
	record *conversationsv1.ConversationEvent
	view   *conversationsv1.ConversationViewChanged
}

type bufferedEvent struct {
	sessionEvent
	size int
}

// eventBuffer 只持有当前运行的瞬时事件，由会话锁保护。
type eventBuffer struct {
	entries        []bufferedEvent
	head           int
	count          int
	size           int
	droppedThrough eventCursor
}

func (b *eventBuffer) add(event sessionEvent) {
	size := proto.Size(event.record)
	for b.count > 0 && (b.count == maxBufferedEvents || b.size+size > maxBufferedBytes) {
		old := &b.entries[b.head]
		b.droppedThrough = old.cursor
		b.size -= old.size
		*old = bufferedEvent{}
		b.head = (b.head + 1) % len(b.entries)
		b.count--
	}
	if size > maxBufferedBytes {
		b.droppedThrough = event.cursor
		return
	}
	if b.count == len(b.entries) {
		entries := make([]bufferedEvent, min(maxBufferedEvents, max(32, 2*b.count)))
		n := copy(entries, b.entries[b.head:])
		copy(entries[n:], b.entries[:b.head])
		b.entries, b.head = entries, 0
	}
	b.entries[(b.head+b.count)%len(b.entries)] = bufferedEvent{event, size}
	b.count++
	b.size += size
}

func (b *eventBuffer) discardItem(itemID string) {
	kept := 0
	for offset := range b.count {
		entry := b.entries[(b.head+offset)%len(b.entries)]
		run := entry.record.GetRun()
		if run.GetItemDelta().GetItemId() == itemID || run.GetItemStarted().GetId() == itemID {
			b.size -= entry.size
			continue
		}
		b.entries[(b.head+kept)%len(b.entries)] = entry
		kept++
	}
	for offset := kept; offset < b.count; offset++ {
		b.entries[(b.head+offset)%len(b.entries)] = bufferedEvent{}
	}
	b.count = kept
}

func (b *eventBuffer) after(cursor eventCursor) []sessionEvent {
	var events []sessionEvent
	for offset := range b.count {
		entry := b.entries[(b.head+offset)%len(b.entries)]
		if entry.cursor.compare(cursor) > 0 {
			events = append(events, entry.sessionEvent)
		}
	}
	return events
}
