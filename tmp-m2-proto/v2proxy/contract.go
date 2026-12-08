package v2proxy

import (
	"context"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var Handshake = plugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "QISHENG_M2_V2PROXY",
	MagicCookieValue: "ok",
}

const PluginName = "v2proxy"

// --- 静态控制服务：PluginRuntimeService（Serve 前唯一注册的静态服务） ---

type PluginRuntimeServer interface {
	Start(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
	Stop(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
}

type PluginRuntimeClient interface {
	Start(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
	Stop(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
}

type pluginRuntimeClient struct{ cc grpc.ClientConnInterface }

func NewPluginRuntimeClient(cc grpc.ClientConnInterface) PluginRuntimeClient {
	return &pluginRuntimeClient{cc: cc}
}

func (c *pluginRuntimeClient) Start(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/qisheng.runtime.v1.PluginRuntimeService/Start", in, out, opts...)
	return out, err
}

func (c *pluginRuntimeClient) Stop(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/qisheng.runtime.v1.PluginRuntimeService/Stop", in, out, opts...)
	return out, err
}

var PluginRuntimeServiceDesc = grpc.ServiceDesc{
	ServiceName: "qisheng.runtime.v1.PluginRuntimeService",
	HandlerType: (*PluginRuntimeServer)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "Start",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(PluginRuntimeServer).Start(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/qisheng.runtime.v1.PluginRuntimeService/Start"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(PluginRuntimeServer).Start(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
		{
			MethodName: "Stop",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(PluginRuntimeServer).Stop(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/qisheng.runtime.v1.PluginRuntimeService/Stop"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(PluginRuntimeServer).Stop(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
	},
}

// --- 模拟业务服务：StorageService（宿主内 inprocgrpc 提供） ---

type StorageServer interface {
	GetPaths(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
}

type StorageClient interface {
	GetPaths(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
}

type storageClient struct{ cc grpc.ClientConnInterface }

func NewStorageClient(cc grpc.ClientConnInterface) StorageClient { return &storageClient{cc: cc} }

func (c *storageClient) GetPaths(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/qisheng.storage.v1.StorageService/GetPaths", in, out, opts...)
	return out, err
}

var StorageServiceDesc = grpc.ServiceDesc{
	ServiceName: "qisheng.storage.v1.StorageService",
	HandlerType: (*StorageServer)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "GetPaths",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(StorageServer).GetPaths(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/qisheng.storage.v1.StorageService/GetPaths"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(StorageServer).GetPaths(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
	},
}

// --- 模拟业务服务：PluginBizService（由插件在 Start 后动态注册，支持 Unary + Bidi） ---

type PluginBizServer interface {
	CallUnary(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
	ServeTunnel(grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue]) error
}

type PluginBizClient interface {
	CallUnary(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
	ServeTunnel(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[wrapperspb.BytesValue, wrapperspb.BytesValue], error)
}

type pluginBizClient struct {
	cc          grpc.ClientConnInterface
	serviceName string
}

func NewPluginBizClient(cc grpc.ClientConnInterface, serviceName string) PluginBizClient {
	return &pluginBizClient{cc: cc, serviceName: serviceName}
}

func (c *pluginBizClient) CallUnary(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/"+c.serviceName+"/CallUnary", in, out, opts...)
	return out, err
}

func (c *pluginBizClient) ServeTunnel(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[wrapperspb.BytesValue, wrapperspb.BytesValue], error) {
	sd := &grpc.StreamDesc{StreamName: "ServeTunnel", ClientStreams: true, ServerStreams: true}
	cs, err := c.cc.NewStream(ctx, sd, "/"+c.serviceName+"/ServeTunnel", opts...)
	if err != nil {
		return nil, err
	}
	return &grpc.GenericClientStream[wrapperspb.BytesValue, wrapperspb.BytesValue]{ClientStream: cs}, nil
}

func NewPluginBizServiceDesc(serviceName string) grpc.ServiceDesc {
	return grpc.ServiceDesc{
		ServiceName: serviceName,
		HandlerType: (*PluginBizServer)(nil),
		Methods: []grpc.MethodDesc{
			{
				MethodName: "CallUnary",
				Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
					in := new(wrapperspb.StringValue)
					if err := dec(in); err != nil {
						return nil, err
					}
					if interceptor == nil {
						return srv.(PluginBizServer).CallUnary(ctx, in)
					}
					info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/" + serviceName + "/CallUnary"}
					return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
						return srv.(PluginBizServer).CallUnary(ctx, req.(*wrapperspb.StringValue))
					})
				},
			},
		},
		Streams: []grpc.StreamDesc{
			{
				StreamName:    "ServeTunnel",
				ClientStreams: true,
				ServerStreams: true,
				Handler: func(srv any, stream grpc.ServerStream) error {
					return srv.(PluginBizServer).ServeTunnel(&grpc.GenericServerStream[wrapperspb.BytesValue, wrapperspb.BytesValue]{ServerStream: stream})
				},
			},
		},
	}
}

// --- go-plugin 适配器：暴露原始 *grpc.ClientConn + *plugin.GRPCBroker ---

type ClientBundle struct {
	Conn    *grpc.ClientConn
	Runtime PluginRuntimeClient
	Broker  *plugin.GRPCBroker
}

type GRPCPlugin struct {
	plugin.NetRPCUnsupportedPlugin
	RegisterRuntime func(broker *plugin.GRPCBroker, s *grpc.Server)
}

func (p *GRPCPlugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	p.RegisterRuntime(broker, s)
	return nil
}

func (p *GRPCPlugin) GRPCClient(_ context.Context, broker *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return &ClientBundle{
		Conn:    c,
		Runtime: NewPluginRuntimeClient(c),
		Broker:  broker,
	}, nil
}
