package kernel

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const eventQueueCapacity = 64

// 桥接在 4 MiB 载荷之外预留 4 KiB。最多 32 字节用于 Protobuf 标签及长度，
// 其余用于主题和 Any 类型 URL，两种运行方式均校验同一个边界。
const eventEnvelopeBytes = 4 << 10
const eventBridgeMessageBytes = maxMessageBytes + eventEnvelopeBytes
const eventTypeURLPrefix = "type.googleapis.com/"

var eventTopicPattern = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}\.[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)

type eventDeclarations struct {
	publishes  map[string]struct{}
	subscribes map[string]struct{}
}

func validateEventDeclarations(manifest *kernelv1.Manifest) (eventDeclarations, error) {
	publishes, err := validateEventTopics(manifest.GetPublishes(), manifest.GetId()+".")
	if err != nil {
		return eventDeclarations{}, fmt.Errorf("发布事件: %w", err)
	}
	subscribes, err := validateEventTopics(manifest.GetSubscribes(), "")
	if err != nil {
		return eventDeclarations{}, fmt.Errorf("订阅事件: %w", err)
	}
	return eventDeclarations{publishes: publishes, subscribes: subscribes}, nil
}

func validateEventTopics(topics []string, prefix string) (map[string]struct{}, error) {
	set := make(map[string]struct{}, len(topics))
	for _, topic := range topics {
		if !eventTopicPattern.MatchString(topic) {
			return nil, fmt.Errorf("事件主题 %q 必须使用 <插件>.<实体>.<动作过去式>", topic)
		}
		if !strings.HasPrefix(topic, prefix) {
			return nil, fmt.Errorf("发布主题 %q 必须使用本插件 ID 前缀 %q", topic, prefix)
		}
		if _, exists := set[topic]; exists {
			return nil, fmt.Errorf("重复声明事件主题 %q", topic)
		}
		set[topic] = struct{}{}
	}
	return set, nil
}

type eventBroker struct {
	// 同一把锁保护订阅索引和队列。发布与取出同时发生时，仍按实际满队列计数。
	mu     sync.Mutex
	topics map[string]map[*eventSubscription]struct{}
}

type eventSubscription struct {
	host    *pluginHost
	topic   string
	queue   []eventPayload
	head    int
	length  int
	ready   chan struct{}
	dropped uint64
	closed  chan struct{}
}

// 进程外发布的契约可能只链接在发布方和订阅方的二进制中。
type eventPayload struct {
	message proto.Message
	wire    *anypb.Any
}

func (h *pluginHost) Publish(topic string, message proto.Message) error {
	return h.publishEvent(topic, eventPayload{message: message})
}

func (h *pluginHost) publishEvent(topic string, payload eventPayload) error {
	if _, declared := h.eventDeclarations.publishes[topic]; !declared {
		return undeclaredEvent(topic, "发布").GRPCStatus().Err()
	}
	if payload.wire == nil {
		message, err := checkMessage(payload.message, true)
		if err != nil {
			return err
		}
		if err := checkEventEnvelope(topic, eventTypeURLPrefix+string(message.ProtoReflect().Descriptor().FullName())); err != nil {
			return err
		}
		// 队列共享只读快照，Recv 交付独立副本。
		payload.message = proto.Clone(message)
	} else {
		if !payload.wire.MessageName().IsValid() {
			return status.Error(codes.InvalidArgument, "事件需要有效的 Protobuf 类型名")
		}
		if len(payload.wire.GetValue()) > maxMessageBytes {
			return status.Error(codes.ResourceExhausted, "事件载荷超过 4 MiB 上限")
		}
		if err := checkEventEnvelope(topic, payload.wire.GetTypeUrl()); err != nil {
			return err
		}
	}
	b := h.eventBroker
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := h.ctx.Err(); err != nil {
		return status.FromContextError(err).Err()
	}
	for sub := range b.topics[topic] {
		sub.queue[(sub.head+sub.length)%eventQueueCapacity] = payload
		if sub.length == eventQueueCapacity {
			sub.head = (sub.head + 1) % eventQueueCapacity
			sub.dropped++
			continue
		}
		if sub.length == 0 {
			close(sub.ready)
		}
		sub.length++
	}
	return nil
}

func checkEventEnvelope(topic, typeURL string) error {
	if len(topic)+len(typeURL) > eventEnvelopeBytes-32 {
		return status.Error(codes.ResourceExhausted, "事件主题和类型名超过封套上限")
	}
	return nil
}

func (h *pluginHost) Subscribe(topic string) (sdk.EventSubscription, error) {
	sub, err := h.subscribeEvent(topic)
	if err != nil {
		return nil, err
	}
	return sub, nil
}

func (h *pluginHost) subscribeEvent(topic string) (*eventSubscription, error) {
	if _, declared := h.eventDeclarations.subscribes[topic]; !declared {
		return nil, undeclaredEvent(topic, "订阅").GRPCStatus().Err()
	}
	b := h.eventBroker
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := h.ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	sub := &eventSubscription{
		host: h, topic: topic, queue: make([]eventPayload, eventQueueCapacity),
		ready: make(chan struct{}), closed: make(chan struct{}),
	}
	if b.topics[topic] == nil {
		b.topics[topic] = make(map[*eventSubscription]struct{})
	}
	b.topics[topic][sub] = struct{}{}
	if h.subscriptions == nil {
		h.subscriptions = make(map[*eventSubscription]struct{})
	}
	h.subscriptions[sub] = struct{}{}
	return sub, nil
}

func (s *eventSubscription) Recv(ctx context.Context) (proto.Message, error) {
	payload, err := s.recv(ctx)
	if err != nil {
		return nil, err
	}
	if payload.wire != nil {
		return payload.wire.UnmarshalNew()
	}
	return proto.Clone(payload.message), nil
}

func (s *eventSubscription) recv(ctx context.Context) (eventPayload, error) {
	b := s.host.eventBroker
	for {
		b.mu.Lock()
		if s.queue == nil || s.host.ctx.Err() != nil {
			b.mu.Unlock()
			return eventPayload{}, io.EOF
		}
		if err := ctx.Err(); err != nil {
			b.mu.Unlock()
			return eventPayload{}, err
		}
		if s.length > 0 {
			message := s.queue[s.head]
			s.queue[s.head] = eventPayload{}
			s.head = (s.head + 1) % eventQueueCapacity
			s.length--
			if s.length == 0 {
				s.ready = make(chan struct{})
			}
			b.mu.Unlock()
			return message, nil
		}
		ready := s.ready
		b.mu.Unlock()
		// 两种唤醒都重新检查订阅状态，使卸载优先返回 EOF。
		select {
		case <-ready:
		case <-ctx.Done():
		}
	}
}

func (s *eventSubscription) Dropped() uint64 {
	b := s.host.eventBroker
	b.mu.Lock()
	defer b.mu.Unlock()
	return s.dropped
}

func (s *eventSubscription) Close() {
	b := s.host.eventBroker
	b.mu.Lock()
	defer b.mu.Unlock()
	s.closeLocked()
}

func (h *pluginHost) closeSubscriptions() {
	b := h.eventBroker
	b.mu.Lock()
	defer b.mu.Unlock()
	for sub := range h.subscriptions {
		sub.closeLocked()
	}
}

func (s *eventSubscription) closeLocked() {
	if s.queue == nil {
		return
	}
	b := s.host.eventBroker
	delete(s.host.subscriptions, s)
	delete(b.topics[s.topic], s)
	if len(b.topics[s.topic]) == 0 {
		delete(b.topics, s.topic)
	}
	if s.length == 0 {
		close(s.ready)
	}
	s.queue = nil
	close(s.closed)
}
