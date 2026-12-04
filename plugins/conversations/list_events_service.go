package conversations

import (
	"sync"

	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
)

// 全局流只通知已提交的索引变更。连接建立或恢复时，订阅者重新读取列表。
type conversationListEvents struct {
	mu          sync.Mutex
	subscribers eventSubscribers[*conversationsv1.ConversationListEvent]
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
