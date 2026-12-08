package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const maxMessageBytes = 4 * 1024 * 1024

type serviceConn struct {
	services    *serviceRegistry
	caller      *pluginHost
	serviceName string
	providerID  string
}

func (c *serviceConn) Invoke(ctx context.Context, method string, request, response any, opts ...grpc.CallOption) error {
	if err := validateCallOptions(opts); err != nil {
		return err
	}
	return sdk.UnaryClientIdentityInterceptor()(tracecontext.OutgoingContext(ctx), method, request, response, nil,
		func(ctx context.Context, method string, req, reply any, _ *grpc.ClientConn, opts ...grpc.CallOption) error {
			return c.invoke(ctx, method, req, reply, opts...)
		}, opts...)
}

func (c *serviceConn) invoke(ctx context.Context, method string, request, response any, opts ...grpc.CallOption) error {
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
	ctx, revokeHop, err := c.prepareOutboundIdentity(ctx, provider)
	if err != nil {
		return err
	}
	defer revokeHop()
	// 通道在服务端 goroutine 中解码，取消返回后仍可能读取交给它的消息。
	return provider.channel.Invoke(ctx, method, proto.Clone(req), response, opts...)
}

func (c *serviceConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if err := validateCallOptions(opts); err != nil {
		return nil, err
	}
	return sdk.StreamClientIdentityInterceptor()(tracecontext.OutgoingContext(ctx), desc, nil, method,
		func(ctx context.Context, desc *grpc.StreamDesc, _ *grpc.ClientConn, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
			return c.newStream(ctx, desc, method, opts...)
		}, opts...)
}

func validateCallOptions(options []grpc.CallOption) error {
	for _, option := range options {
		value := reflect.Indirect(reflect.ValueOf(option))
		if value.IsValid() {
			// 嵌入 CallOption 也能继承凭据的注入行为，因此只接受已知的选项类型。
			switch value.Interface().(type) {
			case grpc.EmptyCallOption, grpc.StaticMethodCallOption, grpc.HeaderCallOption, grpc.TrailerCallOption,
				grpc.PeerCallOption, grpc.FailFastCallOption, grpc.OnFinishCallOption, grpc.MaxRecvMsgSizeCallOption,
				grpc.MaxSendMsgSizeCallOption, grpc.AuthorityOverrideCallOption, grpc.CompressorCallOption,
				grpc.ContentSubtypeCallOption, grpc.ForceCodecCallOption, grpc.ForceCodecV2CallOption,
				grpc.CustomCodecCallOption, grpc.MaxRetryRPCBufferSizeCallOption:
				continue
			}
		}
		return status.Errorf(codes.PermissionDenied, "插件服务连接不允许调用选项 %T", option)
	}
	return nil
}

func (c *serviceConn) newStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	provider, err := c.resolve(ctx, method)
	if err != nil {
		return nil, err
	}
	if desc == nil {
		return nil, status.Error(codes.InvalidArgument, "缺少流式调用的描述")
	}
	ctx, finish := c.bindCall(ctx, provider)
	ctx, revokeHop, err := c.prepareOutboundIdentity(ctx, provider)
	if err != nil {
		finish()
		return nil, err
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			revokeHop()
			finish()
		})
	}
	stream, err := provider.channel.NewStream(ctx, desc, method, opts...)
	if err != nil {
		cleanup()
		return nil, err
	}
	// grpchan 的终结器也会取消流。保持底层流可达，直到它的上下文已取消，
	// 避免终结器抢先关闭通道（终结器不在调用方的 synctest 气泡内）。
	context.AfterFunc(stream.Context(), func() {
		runtime.KeepAlive(stream)
		cleanup()
	})
	return &clientStream{ClientStream: stream, serverStreams: desc.ServerStreams, finish: cleanup}, nil
}

func (c *serviceConn) prepareOutboundIdentity(ctx context.Context, provider serviceProvider) (context.Context, func(), error) {
	var md metadata.MD
	if existing, ok := metadata.FromOutgoingContext(ctx); ok {
		md = existing.Copy()
	} else {
		md = metadata.MD{}
	}
	requestID, err := requestIDFromMetadata(md.Get(tracecontext.MetadataKey))
	if err != nil {
		c.caller.logger.ErrorContext(ctx, "生成 RPC 请求 ID 失败", "error", err)
		return nil, nil, internalError.GRPCStatus().Err()
	}
	md.Set(tracecontext.MetadataKey, requestID)
	md.Delete(proxyHeaderKey)
	requester := systemRequester()
	var source *requesterEntry
	handles := md.Get(sdk.IdentityRequesterHandleKey)
	switch len(handles) {
	case 0:
	case 1:
		if resolved, entry, ok := c.services.requesters.resolve(c.caller.instanceID, handles[0]); ok {
			requester, source = resolved, entry
		} else {
			c.caller.logger.WarnContext(ctx, "请求者句柄无效、已过期或与插件实例不匹配，按系统请求者处理")
		}
	default:
		c.caller.logger.WarnContext(ctx, "出站元数据包含多个请求者句柄，按系统请求者处理")
	}

	// 每一跳先清除保留前缀下的所有身份字段，再写入内核确认的调用方、请求者副本和下游句柄。
	stripIdentityMetadata(md)
	var hopHandle string
	if requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
		hopHandle = c.services.requesters.issueHop(provider.host, requester, source)
		if hopHandle == "" {
			requester = systemRequester()
		}
	}
	md.Set(sdk.IdentityCallerIDKey, c.caller.id)
	if data, err := proto.Marshal(requester); err == nil {
		md.Set(sdk.IdentityRequesterKey, string(data))
	}
	if hopHandle != "" {
		md.Set(sdk.IdentityRequesterHandleKey, hopHandle)
	}
	revoke := func() {
		if hopHandle != "" {
			c.services.requesters.revoke(hopHandle)
		}
	}
	return metadata.NewOutgoingContext(ctx, md), revoke, nil
}

func requestIDFromMetadata(values []string) (string, error) {
	if len(values) == 1 {
		if id, err := uuid.Parse(values[0]); err == nil && id.Version() == 7 {
			return id.String(), nil
		}
	}
	id, err := uuid.NewV7()
	return id.String(), err
}

func (c *serviceConn) resolve(ctx context.Context, method string) (serviceProvider, error) {
	// inprocgrpc 期望标准的 /服务全名/方法名，先校验再交给通道。
	name, _, ok := splitRPCMethod(method)
	if !ok {
		return serviceProvider{}, status.Error(codes.InvalidArgument, "RPC 方法名必须包含服务全名和方法名")
	}
	if name != c.serviceName {
		return serviceProvider{}, errs.New("SERVICE_CONNECTION_MISMATCH", http.StatusForbidden, codes.PermissionDenied,
			fmt.Sprintf("连接绑定到服务 %q，不能调用服务 %q", c.serviceName, name)).GRPCStatus().Err()
	}
	if err := ctx.Err(); err != nil {
		return serviceProvider{}, status.FromContextError(err).Err()
	}
	if err := c.caller.ctx.Err(); err != nil {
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

func splitRPCMethod(method string) (service, rpc string, valid bool) {
	service, rpc, found := strings.Cut(strings.TrimPrefix(method, "/"), "/")
	return service, rpc, found && service != "" && rpc != "" && !strings.Contains(rpc, "/")
}

func (c *serviceConn) bindCall(ctx context.Context, provider serviceProvider) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stopCaller := context.AfterFunc(c.caller.ctx, cancel)
	stopProvider := context.AfterFunc(provider.host.ctx, cancel)
	context.AfterFunc(ctx, func() {
		stopCaller()
		stopProvider()
	})
	if c.caller.ctx.Err() != nil || provider.host.ctx.Err() != nil {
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
