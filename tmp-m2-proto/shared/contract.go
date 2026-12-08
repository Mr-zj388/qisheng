package shared

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var Handshake = plugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "QISHENG_M2_PROTO",
	MagicCookieValue: "ok",
}

const PluginName = "m2proto"

// --- Service 1: PluginSvc (Host -> Plugin) ---

type PluginSvcServer interface {
	SetupBrokers(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
	UnaryCall(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
	BidiTunnel(grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue]) error
	Crash(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
	SpawnGrandchild(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
}

type PluginSvcClient interface {
	SetupBrokers(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
	UnaryCall(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
	BidiTunnel(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[wrapperspb.BytesValue, wrapperspb.BytesValue], error)
	Crash(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
	SpawnGrandchild(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
}

type pluginSvcClient struct{ cc grpc.ClientConnInterface }

func NewPluginSvcClient(cc grpc.ClientConnInterface) PluginSvcClient {
	return &pluginSvcClient{cc: cc}
}

func (c *pluginSvcClient) SetupBrokers(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/m2proto.PluginSvc/SetupBrokers", in, out, opts...)
	return out, err
}

func (c *pluginSvcClient) UnaryCall(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/m2proto.PluginSvc/UnaryCall", in, out, opts...)
	return out, err
}

func (c *pluginSvcClient) BidiTunnel(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[wrapperspb.BytesValue, wrapperspb.BytesValue], error) {
	sd := &PluginSvcDesc.Streams[0]
	cs, err := c.cc.NewStream(ctx, sd, "/m2proto.PluginSvc/BidiTunnel", opts...)
	if err != nil {
		return nil, err
	}
	return &grpc.GenericClientStream[wrapperspb.BytesValue, wrapperspb.BytesValue]{ClientStream: cs}, nil
}

func (c *pluginSvcClient) Crash(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/m2proto.PluginSvc/Crash", in, out, opts...)
	return out, err
}

func (c *pluginSvcClient) SpawnGrandchild(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/m2proto.PluginSvc/SpawnGrandchild", in, out, opts...)
	return out, err
}

var PluginSvcDesc = grpc.ServiceDesc{
	ServiceName: "m2proto.PluginSvc",
	HandlerType: (*PluginSvcServer)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "SetupBrokers",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(PluginSvcServer).SetupBrokers(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/m2proto.PluginSvc/SetupBrokers"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(PluginSvcServer).SetupBrokers(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
		{
			MethodName: "UnaryCall",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(PluginSvcServer).UnaryCall(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/m2proto.PluginSvc/UnaryCall"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(PluginSvcServer).UnaryCall(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
		{
			MethodName: "Crash",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(PluginSvcServer).Crash(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/m2proto.PluginSvc/Crash"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(PluginSvcServer).Crash(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
		{
			MethodName: "SpawnGrandchild",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(PluginSvcServer).SpawnGrandchild(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/m2proto.PluginSvc/SpawnGrandchild"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(PluginSvcServer).SpawnGrandchild(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
	},
	Streams: []grpc.StreamDesc{
		{
			StreamName:    "BidiTunnel",
			ServerStreams: true,
			ClientStreams: true,
			Handler: func(srv any, stream grpc.ServerStream) error {
				return srv.(PluginSvcServer).BidiTunnel(&grpc.GenericServerStream[wrapperspb.BytesValue, wrapperspb.BytesValue]{ServerStream: stream})
			},
		},
	},
}

// --- Service 2: HostCallbackSvc (Plugin -> Host via Broker) ---

type HostCallbackServer interface {
	EchoMetadata(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
	BidiCallback(grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue]) error
}

type HostCallbackClient interface {
	EchoMetadata(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error)
	BidiCallback(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[wrapperspb.BytesValue, wrapperspb.BytesValue], error)
}

type hostCallbackClient struct{ cc grpc.ClientConnInterface }

func NewHostCallbackClient(cc grpc.ClientConnInterface) HostCallbackClient {
	return &hostCallbackClient{cc: cc}
}

func (c *hostCallbackClient) EchoMetadata(ctx context.Context, in *wrapperspb.StringValue, opts ...grpc.CallOption) (*wrapperspb.StringValue, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/m2proto.HostCallback/EchoMetadata", in, out, opts...)
	return out, err
}

func (c *hostCallbackClient) BidiCallback(ctx context.Context, opts ...grpc.CallOption) (grpc.BidiStreamingClient[wrapperspb.BytesValue, wrapperspb.BytesValue], error) {
	sd := &HostCallbackDesc.Streams[0]
	cs, err := c.cc.NewStream(ctx, sd, "/m2proto.HostCallback/BidiCallback", opts...)
	if err != nil {
		return nil, err
	}
	return &grpc.GenericClientStream[wrapperspb.BytesValue, wrapperspb.BytesValue]{ClientStream: cs}, nil
}

var HostCallbackDesc = grpc.ServiceDesc{
	ServiceName: "m2proto.HostCallback",
	HandlerType: (*HostCallbackServer)(nil),
	Methods: []grpc.MethodDesc{
		{
			MethodName: "EchoMetadata",
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(wrapperspb.StringValue)
				if err := dec(in); err != nil {
					return nil, err
				}
				if interceptor == nil {
					return srv.(HostCallbackServer).EchoMetadata(ctx, in)
				}
				info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/m2proto.HostCallback/EchoMetadata"}
				return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
					return srv.(HostCallbackServer).EchoMetadata(ctx, req.(*wrapperspb.StringValue))
				})
			},
		},
	},
	Streams: []grpc.StreamDesc{
		{
			StreamName:    "BidiCallback",
			ServerStreams: true,
			ClientStreams: true,
			Handler: func(srv any, stream grpc.ServerStream) error {
				return srv.(HostCallbackServer).BidiCallback(&grpc.GenericServerStream[wrapperspb.BytesValue, wrapperspb.BytesValue]{ServerStream: stream})
			},
		},
	},
}

// --- Broker Setup Payload ---

type BrokerConfig struct {
	BrokerIDs []uint32 `json:"broker_ids"`
}

func EncodeBrokerConfig(ids ...uint32) string {
	b, _ := json.Marshal(BrokerConfig{BrokerIDs: ids})
	return string(b)
}

func DecodeBrokerConfig(s string) (BrokerConfig, error) {
	var cfg BrokerConfig
	err := json.Unmarshal([]byte(s), &cfg)
	return cfg, err
}

// --- go-plugin GRPCPlugin implementation ---

type GRPCPlugin struct {
	plugin.NetRPCUnsupportedPlugin
	ServerFactory func(broker *plugin.GRPCBroker) PluginSvcServer
}

func (p *GRPCPlugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	s.RegisterService(&PluginSvcDesc, p.ServerFactory(broker))
	return nil
}

type ClientBundle struct {
	Client PluginSvcClient
	Broker *plugin.GRPCBroker
}

func (p *GRPCPlugin) GRPCClient(_ context.Context, broker *plugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return &ClientBundle{
		Client: NewPluginSvcClient(c),
		Broker: broker,
	}, nil
}

// Helper for bidi half-close test
func DrainBidiAndReply(stream grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue], tag string) error {
	var received [][]byte
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		received = append(received, msg.GetValue())
	}
	// After client half-closed Send (EOF), server sends 3 response chunks
	for i := 0; i < 3; i++ {
		payload := fmt.Sprintf("%s:chunk-%d:reqCount=%d", tag, i, len(received))
		if err := stream.Send(wrapperspb.Bytes([]byte(payload))); err != nil {
			return err
		}
	}
	return nil
}
