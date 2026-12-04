package conversations

import (
	"context"
	"errors"
	"net/http"
	"slices"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/proto"
)

func (h *handler) serveEvents(w http.ResponseWriter, r *http.Request, current *session) error {
	value := httpx.LastEventID(r)
	resume := value != ""
	if !resume {
		value = r.URL.Query().Get("after")
	}
	var cursor eventCursor
	if value != "" {
		var err error
		cursor, err = parseEventCursor(value)
		if err != nil {
			return err
		}
	}
	if r.Method == http.MethodHead {
		return serveEventStream(w, r, h.service.ctx, nil, nil, writeSessionEvent)
	}
	current.mu.Lock()
	replay, err := h.service.replayEvents(current, cursor, value != "", resume)
	if err != nil {
		current.mu.Unlock()
		return err
	}
	events := current.subscribers.subscribe()
	current.mu.Unlock()
	defer func() {
		current.mu.Lock()
		delete(current.subscribers, events)
		current.mu.Unlock()
	}()
	return serveEventStream(w, r, h.service.ctx, replay, events, writeSessionEvent)
}

func writeSessionEvent(stream *httpx.SSEWriter, event sessionEvent) error {
	id := ""
	if event.cursor.sequence != 0 {
		id = event.cursor.String()
	}
	return stream.WriteEvent(id, event.record.GetType(), sessionEventForBrowser(event.record))
}

func (h *handler) serveListEvents(w http.ResponseWriter, r *http.Request) error {
	write := func(stream *httpx.SSEWriter, event *conversationsv1.ConversationListEvent) error {
		return stream.WriteEvent("", "conversation_list_changed", event)
	}
	if r.Method == http.MethodHead {
		return serveEventStream(w, r, h.service.ctx, nil, nil, write)
	}
	list := &h.service.listEvents
	list.mu.Lock()
	events := list.subscribers.subscribe()
	list.mu.Unlock()
	defer func() {
		list.mu.Lock()
		delete(list.subscribers, events)
		list.mu.Unlock()
	}()
	return serveEventStream(w, r, h.service.ctx, nil, events, write)
}

func serveEventStream[T any](w http.ResponseWriter, r *http.Request, pluginCtx context.Context, replay []T,
	events <-chan T, write func(*httpx.SSEWriter, T) error) error {
	stream, err := httpx.NewSSEWriter(w, r)
	if errors.Is(err, httpx.ErrSSEHead) {
		return nil
	}
	if err != nil {
		return err
	}
	defer stream.Close()
	for _, event := range replay {
		if err := write(stream, event); err != nil {
			return err
		}
	}
	for {
		select {
		case <-stream.Context().Done():
			return context.Cause(stream.Context())
		case <-pluginCtx.Done():
			return nil
		case event, open := <-events:
			if !open {
				return errors.New("会话事件流客户端读取过慢")
			}
			if err := write(stream, event); err != nil {
				return err
			}
		}
	}
}

func sessionEventForBrowser(record *conversationsv1.ConversationEvent) *conversationsv1.ConversationEvent {
	run := record.GetRun()
	items := record.GetItemsSnapshot().GetItems()
	if run.GetItemStarted().GetProviderData() == nil && run.GetItemCompleted().GetProviderData() == nil &&
		record.GetQuestion().GetItem().GetProviderData() == nil &&
		!slices.ContainsFunc(items, func(item *commonv1.ConversationItem) bool { return item.GetProviderData() != nil }) {
		return record
	}

	// 广播和缓冲区共享原始事件，专有数据留给会话日志和模型回放。
	record = proto.CloneOf(record)
	if item := record.GetRun().GetItemStarted(); item != nil {
		item.ProviderData = nil
	}
	if item := record.GetRun().GetItemCompleted(); item != nil {
		item.ProviderData = nil
	}
	if item := record.GetQuestion().GetItem(); item != nil {
		item.ProviderData = nil
	}
	for _, item := range record.GetItemsSnapshot().GetItems() {
		if item.GetProviderData() != nil {
			item.ProviderData = nil
		}
	}
	return record
}
