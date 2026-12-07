package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const maxMessageBytes = 4 * 1024 * 1024

type serviceConn struct {
	services    *serviceRegistry
	callerCtx   context.Context
	callerID    string
	serviceName string
	providerID  string
}

func (c *serviceConn) Invoke(ctx context.Context, method string, request, response any, opts ...grpc.CallOption) error {
	provider, err := c.resolve(ctx, method)
	if err != nil {
		return err
	}
	req, err := checkMessage(request, true)
	if err != nil {
		return err
	}
	if msg, ok := response.(proto.Message); !ok || !msg.ProtoReflect().IsValid() {
		return status.Error(codes.InvalidArgument, "接收响应需要有效的 Protobuf 消息")
	}
	ctx, finish := c.bindCall(ctx, provider)
	defer finish()
	// 通道在服务端 goroutine 中解码，取消返回后仍可能读取交给它的消息。
	return provider.channel.Invoke(ctx, method, proto.Clone(req), response, opts...)
}

func (c *serviceConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	provider, err := c.resolve(ctx, method)
	if err != nil {
		return nil, err
	}
	if desc == nil {
		return nil, status.Error(codes.InvalidArgument, "缺少流式调用的描述")
	}
	ctx, finish := c.bindCall(ctx, provider)
	stream, err := provider.channel.NewStream(ctx, desc, method, opts...)
	if err != nil {
		finish()
		return nil, err
	}
	// grpchan 的终结器也会取消流。保持底层流可达，直到它的上下文已取消，
	// 避免终结器抢先关闭通道（终结器不在调用方的 synctest 气泡内）。
	context.AfterFunc(stream.Context(), func() { runtime.KeepAlive(stream) })
	return &clientStream{ClientStream: stream, serverStreams: desc.ServerStreams, finish: finish}, nil
}

func (c *serviceConn) resolve(ctx context.Context, method string) (serviceProvider, error) {
	// inprocgrpc 期望标准的 /服务全名/方法名，先校验再交给通道。
	name, rpc, ok := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	if !ok || rpc == "" || strings.Contains(rpc, "/") {
		return serviceProvider{}, status.Error(codes.InvalidArgument, "RPC 方法名必须包含服务全名和方法名")
	}
	if name != c.serviceName {
		return serviceProvider{}, errs.New("SERVICE_CONNECTION_MISMATCH", http.StatusForbidden, codes.PermissionDenied,
			fmt.Sprintf("连接绑定到服务 %q，不能调用服务 %q", c.serviceName, name)).GRPCStatus().Err()
	}
	if err := ctx.Err(); err != nil {
		return serviceProvider{}, status.FromContextError(err).Err()
	}
	if err := c.callerCtx.Err(); err != nil {
		return serviceProvider{}, status.FromContextError(err).Err()
	}

	c.services.mu.RLock()
	defer c.services.mu.RUnlock()
	providers := c.services.providers[name]
	if c.providerID != "" {
		if provider, ok := providers[c.providerID]; ok {
			return provider, nil
		}
		return serviceProvider{}, unavailableService(name, fmt.Sprintf("插件 %q 未提供此服务", c.providerID)).GRPCStatus().Err()
	}
	if len(providers) > 1 {
		return serviceProvider{}, unavailableService(name, "存在多个普通服务提供方").GRPCStatus().Err()
	}
	for _, provider := range providers {
		return provider, nil
	}
	return serviceProvider{}, unavailableService(name, "没有就绪的提供方").GRPCStatus().Err()
}

func (c *serviceConn) bindCall(ctx context.Context, provider serviceProvider) (context.Context, func()) {
	// 每次调用都写入连接绑定的身份，覆盖上游调用留下的身份。
	ctx, cancel := context.WithCancel(c.services.identity.WithCaller(ctx, c.callerID))
	stopCaller := context.AfterFunc(c.callerCtx, cancel)
	stopProvider := context.AfterFunc(provider.ctx, cancel)
	context.AfterFunc(ctx, func() {
		stopCaller()
		stopProvider()
	})
	if c.callerCtx.Err() != nil || provider.ctx.Err() != nil {
		cancel()
	}
	return ctx, func() {
		stopCaller()
		stopProvider()
		cancel()
	}
}

type clientStream struct {
	grpc.ClientStream
	serverStreams bool
	finish        func()
}

func (s *clientStream) SendMsg(message any) error {
	msg, err := checkMessage(message, true)
	if err != nil {
		s.finish()
		return err
	}
	err = s.ClientStream.SendMsg(msg)
	// io.EOF 之后由 RecvMsg 读取服务端的最终状态。
	if err != nil && !errors.Is(err, io.EOF) {
		s.finish()
	}
	return err
}

func (s *clientStream) RecvMsg(message any) error {
	if msg, ok := message.(proto.Message); !ok || !msg.ProtoReflect().IsValid() {
		s.finish()
		return status.Error(codes.InvalidArgument, "接收响应需要有效的 Protobuf 消息")
	}
	err := s.ClientStream.RecvMsg(message)
	if err != nil || !s.serverStreams {
		s.finish()
	}
	return err
}

func checkMessage(message any, request bool) (proto.Message, error) {
	direction := "响应"
	if request {
		direction = "请求"
	}
	msg, ok := message.(proto.Message)
	if !ok || !msg.ProtoReflect().IsValid() {
		if request {
			return nil, status.Error(codes.InvalidArgument, "请求需要有效的 Protobuf 消息")
		}
		return nil, fmt.Errorf("处理函数未返回有效的 Protobuf 消息")
	}
	if size := proto.Size(msg); size > maxMessageBytes {
		return nil, errs.New("SERVICE_MESSAGE_TOO_LARGE", http.StatusRequestEntityTooLarge, codes.ResourceExhausted,
			fmt.Sprintf("%s消息为 %d 字节，超过 4 MiB 上限", direction, size)).GRPCStatus().Err()
	}
	return msg, nil
}
