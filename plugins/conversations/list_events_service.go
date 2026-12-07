package conversations

import (
	"slices"
	"sync"

	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
)

type conversationListEntry struct {
	title     string
	deletedAt string
}

func listEntry(state *conversationsv1.Conversation) conversationListEntry {
	return conversationListEntry{title: state.GetTitle(), deletedAt: state.GetDeletedAt()}
}

// 按实际提交的索引快照判断改名和删除，与积累的运行通知一起发布。
func (s *service) publishIndexedListChanges(current *session, state *conversationsv1.Conversation, count int) {
	events := current.pendingListEvents[:count:count]
	before, after := current.indexedListEntry, listEntry(state)
	id := state.GetMetadata().GetId()
	if before.title != after.title {
		events = append(events, &conversationsv1.ConversationListEvent{
			Type: conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_RENAMED, ConversationId: id,
		})
	}
	if (before.deletedAt == "") != (after.deletedAt == "") {
		kind := conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_DELETED
		if after.deletedAt == "" {
			// 会话恢复后重新进入列表。
			kind = conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_CREATED
		}
		events = append(events, &conversationsv1.ConversationListEvent{Type: kind, ConversationId: id})
	}
	s.listEvents.publish(events...)
	current.indexedListEntry = after
	current.pendingListEvents = slices.Delete(current.pendingListEvents, 0, count)
}

// 全局流通知已提交的索引变更和归档索引同步失败。连接建立或恢复时，订阅者重新读取列表。
type conversationListEvents struct {
	mu          sync.Mutex
	subscribers eventSubscribers[*conversationsv1.ConversationListEvent]
}

func (list *conversationListEvents) subscribe() (<-chan *conversationsv1.ConversationListEvent, func()) {
	list.mu.Lock()
	events := list.subscribers.subscribe()
	list.mu.Unlock()
	return events, func() {
		list.mu.Lock()
		delete(list.subscribers, events)
		list.mu.Unlock()
	}
}

func (list *conversationListEvents) publish(events ...*conversationsv1.ConversationListEvent) {
	if len(events) == 0 {
		return
	}
	list.mu.Lock()
	defer list.mu.Unlock()
	for _, event := range events {
		list.subscribers.publish(event)
	}
}
