package kernel

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (b *hostBridge) RegisterRequester(req *kernelv1.RegisterRequesterRequest, stream grpc.ServerStreamingServer[kernelv1.RegisterRequesterResponse]) error {
	ctx := stream.Context()
	requester := req.GetRequester()
	if !b.host.checkSetRequester(ctx, requester) {
		return stream.Send(&kernelv1.RegisterRequesterResponse{})
	}
	if requester.GetKind() == commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
		return stream.Send(&kernelv1.RegisterRequesterResponse{Requester: systemRequester()})
	}
	store := b.host.services.requesters
	handle := store.registerEntry(ctx, b.host, requester)
	if handle == "" {
		return stream.Send(&kernelv1.RegisterRequesterResponse{Requester: systemRequester()})
	}
	defer func() {
		store.revoke(handle)
		b.host.logger.DebugContext(ctx, "已回收入口请求者登记")
	}()
	if err := stream.Send(&kernelv1.RegisterRequesterResponse{Handle: handle, Requester: requester}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-b.host.ctx.Done():
	}
	return nil
}

func (b *hostBridge) RetainRequester(ctx context.Context, req *kernelv1.RetainRequesterRequest) (*kernelv1.RetainRequesterResponse, error) {
	ttlMS := req.GetTtlMs()
	if ttlMS > math.MaxInt64/int64(time.Millisecond) {
		return nil, status.Error(codes.InvalidArgument, "保留请求者的期限超出范围")
	}
	handle, requester := b.host.retainRequester(ctx, req.GetSourceHandle(), time.Duration(max(0, ttlMS))*time.Millisecond)
	return &kernelv1.RetainRequesterResponse{Handle: handle, Requester: requester}, nil
}

func (b *hostBridge) ReleaseRequester(_ context.Context, req *kernelv1.ReleaseRequesterRequest) (*kernelv1.ReleaseRequesterResponse, error) {
	b.host.services.requesters.release(b.host.instanceID, req.GetHandle(), b.host.logger)
	return &kernelv1.ReleaseRequesterResponse{}, nil
}

func (h *processHost) WithRequester(ctx context.Context, requester *commonv1.Requester) context.Context {
	client := kernelv1.NewHostBridgeServiceClient(h.bridge)
	// 保持登记流与经过认证的入口请求同寿命。
	callCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(h.ctx, cancel)
	stream, err := client.RegisterRequester(callCtx, &kernelv1.RegisterRequesterRequest{Requester: requester})
	if err != nil {
		stop()
		cancel()
		h.logger.WarnContext(ctx, "登记请求者失败", "error", err)
		return ctx
	}
	reply, err := stream.Recv()
	if err != nil {
		stop()
		cancel()
		h.logger.WarnContext(ctx, "登记请求者失败", "error", err)
		return ctx
	}
	go func() {
		defer stop()
		defer cancel()
		_, _ = stream.Recv()
	}()
	if reply.GetRequester() == nil {
		return ctx
	}
	handle := reply.GetHandle()
	derived := withIncomingIdentity(ctx, sdk.CallerID(ctx), reply.GetRequester(), handle)
	if handle == "" {
		return derived
	}
	return context.WithValue(derived, processRegistrationKey{}, processRegistration{entry: ctx, handle: handle})
}

type processRegistrationKey struct{}

type processRegistration struct {
	entry  context.Context
	handle string
}

// WithoutCancel 保留上下文值。SDK 通过原入口同步判断有效性，无须等待
// gRPC 把登记流的取消传给内核。显式保留后签发的新句柄独立于原入口。
func endedProcessRegistration(ctx context.Context, handle string) bool {
	registration, ok := ctx.Value(processRegistrationKey{}).(processRegistration)
	return ok && handle == registration.handle && registration.entry.Err() != nil
}

func (h *processHost) RetainRequester(ctx context.Context, ttl time.Duration) (context.Context, func()) {
	base := context.WithoutCancel(ctx)
	callerID := sdk.CallerID(ctx)
	source := incomingHandle(ctx)
	if source == "" {
		return withIncomingIdentity(base, callerID, systemRequester(), ""), func() {}
	}
	if endedProcessRegistration(ctx, source) {
		h.logger.WarnContext(ctx, cannotRetainRequesterWarning)
		return withIncomingIdentity(base, callerID, systemRequester(), ""), func() {}
	}
	client := kernelv1.NewHostBridgeServiceClient(h.bridge)
	callCtx, cancel := context.WithTimeout(h.ctx, shutdownTimeout)
	defer cancel()
	reply, err := client.RetainRequester(callCtx, &kernelv1.RetainRequesterRequest{SourceHandle: source, TtlMs: ttl.Milliseconds()})
	if err != nil {
		h.logger.WarnContext(ctx, "保留请求者失败，按系统请求者处理", "error", err)
		return withIncomingIdentity(base, callerID, systemRequester(), ""), func() {}
	}
	handle := reply.GetHandle()
	return withIncomingIdentity(base, callerID, reply.GetRequester(), handle), sync.OnceFunc(func() {
		if handle == "" {
			return
		}
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(h.ctx), shutdownTimeout)
		defer cancel()
		if _, err := client.ReleaseRequester(callCtx, &kernelv1.ReleaseRequesterRequest{Handle: handle}); err != nil {
			h.logger.WarnContext(callCtx, "释放请求者失败", "error", err)
		}
	})
}
