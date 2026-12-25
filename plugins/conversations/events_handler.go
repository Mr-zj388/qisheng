package conversations

import (
	"context"
	"errors"
	"net/http"
	"slices"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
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
	current.mu.Lock()
	if current.state.GetDeletedAt() != "" {
		current.mu.Unlock()
		return errNotFound
	}
	if r.Method == http.MethodHead {
		current.mu.Unlock()
		return h.serveEventStream(w, r, streamSubscription{})
	}
	if cursor.sequence > current.sequence {
		current.mu.Unlock()
		return errInvalidEventCursor
	}
	// 视图修订号用于发现离线期间的切换，也涵盖只写索引的分支切换。
	query := r.URL.Query()
	trackView := query.Has("viewRevision")
	if trackView && query.Get("viewRevision") != current.viewRevision {
		revision := current.viewRevision
		current.mu.Unlock()
		stream, err := httpx.NewSSEWriter(w, r)
		if err != nil {
			return err
		}
		defer stream.Close()
		return stream.WriteEvent(value, "conversation_view_changed", &conversationsv1.ConversationViewChanged{ViewRevision: revision})
	}
	replay := current.captureReplay(cursor, value != "", resume)
	events := current.subscribers.subscribe()
	listEvents, unsubscribe := h.service.listEvents.subscribe()
	current.mu.Unlock()
	defer func() {
		current.mu.Lock()
		delete(current.subscribers, events)
		current.mu.Unlock()
	}()
	defer unsubscribe()
	return h.serveEventStream(w, r, streamSubscription{events: events, list: listEvents, replay: replay, trackView: trackView})
}

func (h *handler) serveListEvents(w http.ResponseWriter, r *http.Request) error {
	if r.Method == http.MethodHead {
		return h.serveEventStream(w, r, streamSubscription{})
	}
	events, unsubscribe := h.service.listEvents.subscribe()
	defer unsubscribe()
	return h.serveEventStream(w, r, streamSubscription{list: events})
}

type streamSubscription struct {
	events    <-chan sessionEvent
	list      <-chan *conversationsv1.ConversationListEvent
	replay    sessionReplay
	trackView bool
}

func (h *handler) serveEventStream(w http.ResponseWriter, r *http.Request, subscription streamSubscription) error {
	stream, err := httpx.NewSSEWriter(w, r)
	if errors.Is(err, httpx.ErrSSEHead) {
		return nil
	}
	if err != nil {
		return err
	}
	defer stream.Close()
	lastID := ""
	if subscription.events != nil {
		lastID = httpx.LastEventID(r)
	}
	write := func(event sessionEvent) error {
		if event.view != nil {
			if subscription.trackView {
				return stream.WriteEvent(lastID, "conversation_view_changed", event.view)
			}
			return nil
		}
		if event.cursor.sequence != 0 {
			lastID = event.cursor.String()
		}
		return stream.WriteEvent(lastID, event.record.GetType(), sessionEventForBrowser(event.record))
	}
	if err := h.service.writeReplay(stream.Context(), subscription.replay, write); err != nil {
		return err
	}
	for {
		select {
		case <-stream.Context().Done():
			return context.Cause(stream.Context())
		case <-h.service.ctx.Done():
			return nil
		case event, open := <-subscription.events:
			if !open {
				return errors.New("会话事件流客户端读取过慢")
			}
			if err := write(event); err != nil {
				return err
			}
		case event, open := <-subscription.list:
			if !open {
				return errors.New("会话列表事件流客户端读取过慢")
			}
			// 同一连接上的列表通知沿用当前详情游标。
			if err := stream.WriteEvent(lastID, "conversation_list_changed", event); err != nil {
				return err
			}
		}
	}
}

func sessionEventForBrowser(record *conversationsv1.ConversationEvent) *conversationsv1.ConversationEvent {
	run := record.GetRun()
	items := record.GetItemsSnapshot().GetItems()
	needsStrip := run.GetItemStarted().GetProviderData() != nil ||
		run.GetItemCompleted().GetProviderData() != nil ||
		len(run.GetItemDelta().GetProviderDataDelta()) != 0 ||
		record.GetQuestion().GetItem().GetProviderData() != nil ||
		hasImageMetadata(run.GetItemStarted()) ||
		hasImageMetadata(run.GetItemCompleted()) ||
		hasImageMetadata(record.GetQuestion().GetItem()) ||
		slices.ContainsFunc(items, func(item *commonv1.ConversationItem) bool {
			return item.GetProviderData() != nil || hasImageMetadata(item)
		})
	if !needsStrip {
		return record
	}

	// 广播和缓冲区共享原始事件，专有数据与附件内部元数据留给会话日志和模型回放。
	record = proto.CloneOf(record)
	if item := record.GetRun().GetItemStarted(); item != nil {
		item.ProviderData = nil
		stripItemImageMetadata(item)
	}
	if item := record.GetRun().GetItemCompleted(); item != nil {
		item.ProviderData = nil
		stripItemImageMetadata(item)
	}
	if delta := record.GetRun().GetItemDelta(); delta != nil {
		delta.ProviderDataDelta = nil
	}
	if item := record.GetQuestion().GetItem(); item != nil {
		item.ProviderData = nil
		stripItemImageMetadata(item)
	}
	for _, item := range record.GetItemsSnapshot().GetItems() {
		item.ProviderData = nil
		stripItemImageMetadata(item)
	}
	return record
}
