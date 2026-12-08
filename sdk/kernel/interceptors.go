package kernel

import (
	"context"
	"errors"
	"runtime/debug"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"github.com/fullstorydev/grpchan/inprocgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func (h *pluginHost) newChannel() *inprocgrpc.Channel {
	channel := new(inprocgrpc.Channel).WithCloner(frameCloner{})
	channel.WithServerUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (response any, err error) {
		err = h.handleRPC(ctx, info.FullMethod, func(ctx context.Context) error {
			response, err = handler(ctx, req)
			if err != nil {
				return err
			}
			response, err = checkMessage(response, false)
			return err
		})
		return response, err
	})
	channel.WithServerStreamInterceptor(func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := stream.Context()
		if len(metadata.ValueFromIncomingContext(ctx, proxyHeaderKey)) != 0 {
			md, _ := metadata.FromIncomingContext(ctx)
			md.Delete(proxyHeaderKey)
			ctx = metadata.NewIncomingContext(ctx, md)
			ctx = grpc.NewContextWithServerTransportStream(ctx, proxyHeaderTransport{grpc.ServerTransportStreamFromContext(ctx)})
		}
		return h.handleRPC(ctx, info.FullMethod, func(ctx context.Context) error {
			return handler(srv, &serverStream{ServerStream: stream, ctx: ctx})
		})
	})
	return channel
}

func (h *pluginHost) handleRPC(ctx context.Context, method string, handle func(context.Context) error) (err error) {
	h.rpcMu.Lock()
	if h.closing {
		h.rpcMu.Unlock()
		return status.Error(codes.Canceled, "提供方正在卸载")
	}
	h.activeRPCs.Add(1)
	h.rpcMu.Unlock()
	defer h.activeRPCs.Done()

	caller := sdk.CallerID(ctx)
	logger := h.logger.With("method", method, "caller_id", caller)
	requestID, idErr := requestIDFromMetadata(metadata.ValueFromIncomingContext(ctx, tracecontext.MetadataKey))
	if idErr != nil {
		logger.ErrorContext(ctx, "生成 RPC 请求 ID 失败", "error", idErr)
		return internalError.GRPCStatus().Err()
	}
	ctx = tracecontext.WithRequestID(ctx, requestID)
	logger = logger.With("request_id", requestID)
	started := time.Now()
	defer func() {
		if recovered := recover(); recovered != nil {
			logger.ErrorContext(ctx, "RPC 处理函数 panic", "panic", recovered, "stack", string(debug.Stack()))
			err = internalError.GRPCStatus().Err()
		}
		logger.DebugContext(ctx, "插件 RPC 已结束", "grpc_code", status.Code(err).String(), "duration", time.Since(started))
	}()

	err = handle(ctx)
	if err == nil {
		return nil
	}
	// 保留业务详情及状态自身的文案，避免把包装错误的内部上下文发给插件。
	var grpcErr interface{ GRPCStatus() *status.Status }
	if errors.As(err, &grpcErr) {
		if st := grpcErr.GRPCStatus(); st != nil {
			return st.Err()
		}
	}
	if errors.Is(err, context.Canceled) {
		return status.FromContextError(context.Canceled).Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(context.DeadlineExceeded).Err()
	}
	logger.ErrorContext(ctx, "处理插件 RPC 失败", "error", err)
	return internalError.GRPCStatus().Err()
}

type serverStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *serverStream) Context() context.Context {
	return s.ctx
}

func (s *serverStream) SendHeader(md metadata.MD) error {
	if transport, proxied := grpc.ServerTransportStreamFromContext(s.ctx).(proxyHeaderTransport); proxied {
		return transport.SendHeader(md)
	}
	return s.ServerStream.SendHeader(md)
}

func (s *serverStream) SendMsg(message any) error {
	msg, err := checkMessage(message, false)
	if err != nil {
		return err
	}
	return s.ServerStream.SendMsg(msg)
}
