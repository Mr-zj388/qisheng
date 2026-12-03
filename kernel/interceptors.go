package kernel

import (
	"context"
	"errors"
	"runtime/debug"
	"time"

	"github.com/Mr-zj388/qisheng/internal/tracecontext"
	"github.com/Mr-zj388/qisheng/kernel/internal/rpccontext"
	"github.com/fullstorydev/grpchan/inprocgrpc"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (h *pluginHost) newChannel() *inprocgrpc.Channel {
	channel := &inprocgrpc.Channel{}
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
		return h.handleRPC(stream.Context(), info.FullMethod, func(ctx context.Context) error {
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

	clientCtx := inprocgrpc.ClientContext(ctx)
	ctx = h.services.identity.Transfer(ctx, clientCtx)
	caller := rpccontext.CallerID(ctx)
	logger := h.logger.With("method", method, "caller_id", caller)
	requestID := tracecontext.RequestID(clientCtx)
	if requestID == "" {
		id, err := uuid.NewV7()
		if err != nil {
			logger.ErrorContext(ctx, "生成 RPC 请求 ID 失败", "error", err)
			return internalError.GRPCStatus().Err()
		}
		requestID = id.String()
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

func (s *serverStream) SendMsg(message any) error {
	msg, err := checkMessage(message, false)
	if err != nil {
		return err
	}
	return s.ServerStream.SendMsg(msg)
}
