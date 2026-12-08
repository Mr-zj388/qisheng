package kernel

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// ServePlugin 在插件子进程中提供固定两通道协议，直到宿主关闭连接。
func ServePlugin(plugin sdk.Plugin, logger *slog.Logger) error {
	// 这两个环境变量由 go-plugin 的握手注入，插件不得以明文或独立端口运行。
	if os.Getenv("PLUGIN_CLIENT_CERT") == "" || os.Getenv("PLUGIN_MULTIPLEX_GRPC") != "true" {
		return fmt.Errorf("进程外插件必须由启用自动双向 TLS 和 Broker 复用的宿主启动")
	}
	manifest := plugin.Manifest()
	declarations, err := validatePluginDeclarations(manifest)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host := &pluginHost{
		id: manifest.GetId(), ctx: ctx, logger: logger.With("plugin_id", manifest.GetId()),
		provides: declarations.provides, dependencies: declarations.dependencies,
	}
	host.channel = host.newChannel()
	runtime := &pluginRuntimeServer{plugin: plugin, host: host, cancel: cancel, startDone: make(chan struct{})}
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: processHandshake,
		Plugins:         goplugin.PluginSet{processPluginName: &processTransport{server: runtime}},
		GRPCServer: func(options []grpc.ServerOption) *grpc.Server {
			return proxyServer(append(options, grpc.StatsHandler(runtime)), runtime.forward)
		},
		Logger: hclog.NewNullLogger(),
	})
	return nil
}

type pluginRuntimeServer struct {
	kernelv1.UnimplementedPluginRuntimeServiceServer
	plugin    sdk.Plugin
	broker    *goplugin.GRPCBroker
	host      *pluginHost
	bridge    *grpc.ClientConn
	cancel    context.CancelFunc
	startDone chan struct{}

	mu       sync.Mutex
	started  bool
	ready    bool
	stopping bool
	active   sync.WaitGroup
}

func (r *pluginRuntimeServer) Start(ctx context.Context, req *kernelv1.PluginRuntimeServiceStartRequest) (*kernelv1.PluginRuntimeServiceStartResponse, error) {
	if req.GetPluginId() != r.host.id {
		return nil, status.Error(codes.FailedPrecondition, "命令启动的插件与宿主指定的插件不一致")
	}
	r.mu.Lock()
	if r.started || r.stopping {
		r.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "插件已启动或正在停止")
	}
	r.started = true
	r.mu.Unlock()
	defer close(r.startDone)
	stopCancel := context.AfterFunc(ctx, r.cancel)
	defer stopCancel()

	conn, err := r.broker.DialWithOptions(hostBridgeID, grpc.WithDefaultCallOptions(
		grpc.MaxCallRecvMsgSize(maxMessageBytes), grpc.MaxCallSendMsgSize(maxMessageBytes)))
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "连接内核宿主桥接: %v", err)
	}
	r.bridge = conn
	r.host.config = req.GetConfigJson()
	r.host.fail = func(err error) {
		ctx, cancel := context.WithTimeout(r.host.ctx, shutdownTimeout)
		defer cancel()
		_, reportErr := kernelv1.NewHostBridgeServiceClient(conn).ReportFailure(ctx, &kernelv1.ReportFailureRequest{Reason: err.Error()})
		if reportErr != nil && ctx.Err() == nil {
			r.host.logger.WarnContext(ctx, "报告插件受管任务失败", "error", reportErr)
		}
	}
	if err := r.plugin.Start(r.host.ctx, &processHost{pluginHost: r.host, bridge: conn}); err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "启动插件: %v", err)
	}
	if err := r.host.sealRegistration(); err != nil {
		return nil, status.Error(codes.FailedPrecondition, err.Error())
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping || ctx.Err() != nil {
		return nil, status.Error(codes.Canceled, "插件正在停止")
	}
	r.ready = true
	return &kernelv1.PluginRuntimeServiceStartResponse{}, nil
}

func (r *pluginRuntimeServer) Stop(context.Context, *kernelv1.PluginRuntimeServiceStopRequest) (*kernelv1.PluginRuntimeServiceStopResponse, error) {
	r.mu.Lock()
	if r.stopping {
		r.mu.Unlock()
		return nil, status.Error(codes.FailedPrecondition, "插件正在停止")
	}
	r.stopping = true
	r.ready = false
	started := r.started
	r.mu.Unlock()
	r.cancel()
	if started {
		<-r.startDone
	}
	r.active.Wait()
	if r.bridge != nil {
		defer func() { _ = r.bridge.Close() }()
	}
	if err := r.host.stop(); err != nil {
		return nil, status.Errorf(codes.Internal, "清理插件: %v", err)
	}
	return &kernelv1.PluginRuntimeServiceStopResponse{}, nil
}

func (r *pluginRuntimeServer) forward(_ any, stream grpc.ServerStream) error {
	r.mu.Lock()
	if !r.ready {
		r.mu.Unlock()
		return status.Error(codes.Unavailable, "插件服务未就绪或正在卸载")
	}
	r.active.Add(1)
	r.mu.Unlock()
	ctx := stream.Context()
	ctx.Value(runtimeRPCKey{}).(*runtimeRPC).admitted = true
	method, _ := grpc.MethodFromServerStream(stream)
	md, _ := metadata.FromIncomingContext(ctx)
	return proxyRPC(metadata.NewOutgoingContext(ctx, proxyMetadata(md)), stream, r.host.channel, method)
}

type runtimeRPCKey struct{}
type runtimeRPC struct{ admitted bool }

func (*pluginRuntimeServer) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return context.WithValue(ctx, runtimeRPCKey{}, new(runtimeRPC))
}

func (r *pluginRuntimeServer) HandleRPC(ctx context.Context, event stats.RPCStats) {
	// gRPC 在 handler 返回后才写入最终状态。等待 End，确保停止确认排在
	// 已接收业务调用的尾帧之后，再由内核关闭主通道。
	if _, done := event.(*stats.End); done && ctx.Value(runtimeRPCKey{}).(*runtimeRPC).admitted {
		r.active.Done()
	}
}

func (*pluginRuntimeServer) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (*pluginRuntimeServer) HandleConn(context.Context, stats.ConnStats) {}

type processHost struct {
	*pluginHost
	bridge *grpc.ClientConn
}

func (h *processHost) Dependency(serviceName string) (grpc.ClientConnInterface, error) {
	if err := h.checkDependency(serviceName); err != nil {
		return nil, err
	}
	return processDependency{bridge: h.bridge, serviceName: serviceName}, nil
}

func (*processHost) Providers(string) ([]sdk.Provider, error) {
	return nil, status.Error(codes.Unimplemented, "进程外宿主尚未提供扩展点查询")
}

func (*processHost) Publish(string, proto.Message) error {
	return status.Error(codes.Unimplemented, "进程外宿主尚未提供事件发布")
}

func (*processHost) Subscribe(string) (sdk.EventSubscription, error) {
	return nil, status.Error(codes.Unimplemented, "进程外宿主尚未提供事件订阅")
}

func (h *processHost) WithRequester(ctx context.Context, _ *commonv1.Requester) context.Context {
	h.logger.WarnContext(ctx, "进程外宿主尚未提供请求者登记")
	return ctx
}

func (h *processHost) RetainRequester(ctx context.Context, _ time.Duration) (context.Context, func()) {
	h.logger.WarnContext(ctx, "进程外宿主尚未提供请求者保留")
	return ctx, func() {}
}

type processDependency struct {
	bridge      *grpc.ClientConn
	serviceName string
}

func (d processDependency) outgoing(ctx context.Context) context.Context {
	ctx = sdk.OutgoingIdentityContext(tracecontext.OutgoingContext(ctx))
	md, _ := metadata.FromOutgoingContext(ctx)
	if md == nil {
		md = metadata.MD{}
	}
	md.Set(targetServiceKey, d.serviceName)
	return metadata.NewOutgoingContext(ctx, md)
}

func (d processDependency) Invoke(ctx context.Context, method string, req, resp any, opts ...grpc.CallOption) error {
	return d.bridge.Invoke(d.outgoing(ctx), method, req, resp, opts...)
}

func (d processDependency) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	return d.bridge.NewStream(d.outgoing(ctx), desc, method, opts...)
}
