package sdk

import (
	"context"

	"google.golang.org/protobuf/proto"
)

// EventSubscription 接收一个主题在订阅之后发布的事件。方法可并发调用。
type EventSubscription interface {
	// Recv 等待队列中最旧的消息。订阅结束时返回 io.EOF，调用取消时返回上下文错误。
	Recv(ctx context.Context) (proto.Message, error)
	// Dropped 返回队列溢出时丢弃的累计消息数，结束后仍可读取。
	Dropped() uint64
	// Close 结束订阅并丢弃队列中的消息。可以重复调用。
	Close()
}
