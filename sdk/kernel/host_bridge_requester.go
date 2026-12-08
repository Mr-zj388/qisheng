package kernel

import (
	"context"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc"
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
	defer store.revoke(handle)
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
	handle, requester := b.host.retainRequester(ctx, req.GetSourceHandle(), time.Duration(req.GetTtlNs()))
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
	return withIncomingIdentity(ctx, sdk.CallerID(ctx), reply.GetRequester(), reply.GetHandle())
}

func (h *processHost) RetainRequester(ctx context.Context, ttl time.Duration) (context.Context, func()) {
	base := context.WithoutCancel(ctx)
	callerID := sdk.CallerID(ctx)
	source := incomingHandle(ctx)
	if source == "" {
		return withIncomingIdentity(base, callerID, systemRequester(), ""), func() {}
	}
	client := kernelv1.NewHostBridgeServiceClient(h.bridge)
	callCtx, cancel := context.WithTimeout(h.ctx, shutdownTimeout)
	defer cancel()
	reply, err := client.RetainRequester(callCtx, &kernelv1.RetainRequesterRequest{SourceHandle: source, TtlNs: ttl.Nanoseconds()})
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
