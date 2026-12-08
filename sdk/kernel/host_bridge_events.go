package kernel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

func (b *hostBridge) PublishEvent(_ context.Context, req *kernelv1.PublishEventRequest) (*kernelv1.PublishEventResponse, error) {
	if err := b.host.publishEvent(req.GetTopic(), eventPayload{wire: req.GetEvent()}); err != nil {
		return nil, err
	}
	return &kernelv1.PublishEventResponse{}, nil
}

func (b *hostBridge) SubscribeEvents(req *kernelv1.SubscribeEventsRequest, stream grpc.ServerStreamingServer[kernelv1.SubscribeEventsResponse]) error {
	sub, err := b.host.subscribeEvent(req.GetTopic())
	if err != nil {
		return err
	}
	b.eventMu.Lock()
	b.nextEventSub++
	id := b.nextEventSub
	if b.eventSubs == nil {
		b.eventSubs = make(map[uint64]*eventSubscription)
	}
	b.eventSubs[id] = sub
	b.eventMu.Unlock()
	defer func() {
		sub.Close()
		b.eventMu.Lock()
		delete(b.eventSubs, id)
		b.eventMu.Unlock()
	}()
	if err := stream.Send(&kernelv1.SubscribeEventsResponse{SubscriptionId: id}); err != nil {
		return err
	}
	select {
	case <-stream.Context().Done():
		return nil
	case <-b.host.ctx.Done():
		sub.Close()
	case <-sub.closed:
	}
	return stream.Send(&kernelv1.SubscribeEventsResponse{DroppedCount: sub.Dropped()})
}

func (b *hostBridge) eventSubscription(id uint64) (*eventSubscription, error) {
	b.eventMu.Lock()
	defer b.eventMu.Unlock()
	sub := b.eventSubs[id]
	if sub == nil {
		return nil, status.Error(codes.NotFound, "事件订阅不存在或已结束")
	}
	return sub, nil
}

func (b *hostBridge) RecvEvent(ctx context.Context, req *kernelv1.RecvEventRequest) (*kernelv1.RecvEventResponse, error) {
	sub, err := b.eventSubscription(req.GetSubscriptionId())
	if err != nil {
		return nil, err
	}
	payload, err := sub.recv(ctx)
	if errors.Is(err, io.EOF) {
		return &kernelv1.RecvEventResponse{}, nil
	}
	if err != nil {
		return nil, status.FromContextError(err).Err()
	}
	if payload.wire == nil {
		payload.wire, err = anypb.New(payload.message)
		if err != nil {
			return nil, status.Error(codes.Internal, "编码事件失败")
		}
	}
	return &kernelv1.RecvEventResponse{Event: payload.wire}, nil
}

func (b *hostBridge) GetEventSubscription(_ context.Context, req *kernelv1.GetEventSubscriptionRequest) (*kernelv1.GetEventSubscriptionResponse, error) {
	sub, err := b.eventSubscription(req.GetSubscriptionId())
	if err != nil {
		return nil, err
	}
	return &kernelv1.GetEventSubscriptionResponse{DroppedCount: sub.Dropped()}, nil
}

func (b *hostBridge) CloseEventSubscription(_ context.Context, req *kernelv1.CloseEventSubscriptionRequest) (*kernelv1.CloseEventSubscriptionResponse, error) {
	sub, err := b.eventSubscription(req.GetSubscriptionId())
	if err != nil {
		return nil, err
	}
	sub.Close()
	return &kernelv1.CloseEventSubscriptionResponse{DroppedCount: sub.Dropped()}, nil
}

func (h *processHost) Publish(topic string, message proto.Message) error {
	if _, err := checkMessage(message, true); err != nil {
		return err
	}
	event, err := anypb.New(message)
	if err != nil {
		return status.Errorf(codes.InvalidArgument, "编码事件: %v", err)
	}
	_, err = kernelv1.NewHostBridgeServiceClient(h.bridge).PublishEvent(h.ctx,
		&kernelv1.PublishEventRequest{Topic: topic, Event: event}, grpc.MaxCallSendMsgSize(eventBridgeMessageBytes))
	return err
}

// 订阅流承载订阅生命周期，Recv 用独立调用按需取出一条，避免 gRPC
// 预取改变内核 64 条队列的容量及实时丢弃计数。
func (h *processHost) Subscribe(topic string) (sdk.EventSubscription, error) {
	client := kernelv1.NewHostBridgeServiceClient(h.bridge)
	ctx, cancel := context.WithCancel(context.WithoutCancel(h.ctx))
	cancelOnStop := context.AfterFunc(h.ctx, cancel)
	defer cancelOnStop()
	stream, err := client.SubscribeEvents(ctx, &kernelv1.SubscribeEventsRequest{Topic: topic})
	if err != nil {
		cancel()
		return nil, err
	}
	first, err := stream.Recv()
	if err != nil {
		cancel()
		return nil, err
	}
	sub := &processEventSubscription{client: client, logger: h.logger, id: first.GetSubscriptionId(), hostCtx: h.ctx, ctx: ctx, cancel: cancel}
	go func() {
		defer cancel()
		last, err := stream.Recv()
		if err == nil {
			sub.recordDropped(last.GetDroppedCount())
		}
	}()
	return sub, nil
}

type processEventSubscription struct {
	client  kernelv1.HostBridgeServiceClient
	logger  *slog.Logger
	id      uint64
	hostCtx context.Context
	ctx     context.Context
	cancel  context.CancelFunc
	close   sync.Once

	mu      sync.Mutex
	dropped uint64
}

func (s *processEventSubscription) Recv(ctx context.Context) (proto.Message, error) {
	if s.ctx.Err() != nil || s.hostCtx.Err() != nil {
		return nil, io.EOF
	}
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.hostCtx, cancel)
	defer stop()
	defer cancel()
	reply, err := s.client.RecvEvent(callCtx, &kernelv1.RecvEventRequest{SubscriptionId: s.id},
		grpc.MaxCallRecvMsgSize(eventBridgeMessageBytes))
	switch {
	case err == nil && reply.GetEvent() != nil:
		return reply.GetEvent().UnmarshalNew()
	case err == nil:
		return nil, io.EOF
	case s.ctx.Err() != nil || s.hostCtx.Err() != nil || status.Code(err) == codes.Unavailable || status.Code(err) == codes.NotFound:
		return nil, io.EOF
	case ctx.Err() != nil:
		return nil, ctx.Err()
	default:
		return nil, err
	}
}

func (s *processEventSubscription) Close() {
	s.close.Do(func() {
		defer s.cancel()
		if s.ctx.Err() != nil {
			return
		}
		ctx, cancel := context.WithTimeout(s.ctx, shutdownTimeout)
		defer cancel()
		reply, err := s.client.CloseEventSubscription(ctx, &kernelv1.CloseEventSubscriptionRequest{SubscriptionId: s.id})
		s.updateDropped("关闭事件订阅失败", reply.GetDroppedCount(), err)
	})
}

func (s *processEventSubscription) Dropped() uint64 {
	if s.ctx.Err() == nil {
		ctx, cancel := context.WithTimeout(s.ctx, shutdownTimeout)
		defer cancel()
		reply, err := s.client.GetEventSubscription(ctx, &kernelv1.GetEventSubscriptionRequest{SubscriptionId: s.id})
		s.updateDropped("查询事件订阅失败", reply.GetDroppedCount(), err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}

func (s *processEventSubscription) updateDropped(message string, dropped uint64, err error) {
	if err == nil {
		s.recordDropped(dropped)
	} else if s.ctx.Err() == nil && status.Code(err) != codes.NotFound {
		// 流已经结束时，终帧保存的计数仍可读取。
		s.logger.Warn(message, "error", err)
	}
}

func (s *processEventSubscription) recordDropped(dropped uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dropped = max(s.dropped, dropped)
}
