package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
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
		return fmt.Errorf("插件 %q 的清单无效: %w", manifest.GetId(), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	host := &pluginHost{
		id: manifest.GetId(), ctx: ctx, logger: processPluginLogger(os.Stderr, logger).With("plugin_id", manifest.GetId()),
		provides: declarations.provides, dependencies: declarations.dependencies,
	}
	host.channel = host.newChannel()
	runtime := &pluginRuntimeServer{plugin: plugin, host: host, cancel: cancel, startDone: make(chan struct{})}
	// 已知上游竞态，复核于 2026-12-08，下次升级 go-plugin 时复核。
	// github.com/hashicorp/go-plugin@v1.8.0 创建复用器并启动 acceptSession：
	// https://github.com/hashicorp/go-plugin/blob/v1.8.0/server.go#L392-L394
	// https://github.com/hashicorp/go-plugin/blob/v1.8.0/internal/grpcmux/grpc_server_muxer.go#L59
	// 该协程调用 github.com/hashicorp/yamux@v0.1.2 的 DefaultConfig 读取 os.Stderr，
	// 与 Serve 改写 os.Stdout、os.Stderr 无同步。随后 hclog 覆盖 cfg.Logger，
	// 同时 cfg.LogOutput 置 nil，读到的值从未用于输出，因此不影响运行。
	// https://github.com/hashicorp/go-plugin/blob/v1.8.0/internal/grpcmux/grpc_server_muxer.go#L77-L81
	// https://github.com/hashicorp/go-plugin/blob/v1.8.0/server.go#L492-L493
	// https://github.com/hashicorp/yamux/blob/v0.1.2/mux.go#L71
	// go-plugin 发布在接收协程外构造 yamux 配置的版本后，移除 childrace 的精确豁免。
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: processHandshake,
		Plugins:         goplugin.PluginSet{processPluginName: &processTransport{server: runtime}},
		GRPCServer: func(options []grpc.ServerOption) *grpc.Server {
			return proxyServer(options, runtime.forward, maxMessageBytes)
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
	cancel    context.CancelFunc
	startDone chan struct{}

	mu       sync.Mutex
	started  bool
	ready    bool
	stopping bool
	active   sync.WaitGroup
}

func (r *pluginRuntimeServer) StartPlugin(ctx context.Context, req *kernelv1.StartPluginRequest) (*kernelv1.StartPluginResponse, error) {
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

	conn, err := r.broker.DialWithOptions(hostBridgeID, grpc.WithIdleTimeout(0), grpc.WithDefaultCallOptions(
		grpc.MaxCallRecvMsgSize(maxMessageBytes), grpc.MaxCallSendMsgSize(maxMessageBytes)))
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "连接内核宿主桥接: %v", err)
	}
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
	return &kernelv1.StartPluginResponse{}, nil
}

func (r *pluginRuntimeServer) StopPlugin(ctx context.Context, req *kernelv1.StopPluginRequest) (*kernelv1.StopPluginResponse, error) {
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
	cleanupErr := r.host.stop()
	if marker := req.GetStdioMarker(); marker != "" {
		// 先换行以结束插件未写完的最后一行，再分别确认两个输出管道。
		_, stdoutErr := fmt.Fprintf(os.Stdout, "\n%s\n", marker)
		_, stderrErr := fmt.Fprintf(os.Stderr, "\n%s\n", marker)
		if err := errors.Join(stdoutErr, stderrErr); err != nil {
			return nil, status.Errorf(codes.Internal, "写入同步输出标记: %v", errors.Join(cleanupErr, err))
		}
		if err := grpc.SetTrailer(ctx, metadata.Pairs(stdioMarkerWrittenKey, "1")); err != nil {
			return nil, err
		}
	}
	if cleanupErr != nil {
		return nil, status.Errorf(codes.Internal, "清理插件: %v", cleanupErr)
	}
	return &kernelv1.StopPluginResponse{}, nil
}

func (r *pluginRuntimeServer) forward(_ any, stream grpc.ServerStream) error {
	r.mu.Lock()
	if !r.ready {
		r.mu.Unlock()
		return status.Error(codes.Unavailable, "插件服务未就绪或正在卸载")
	}
	r.active.Add(1)
	r.mu.Unlock()
	defer r.active.Done()
	ctx := stream.Context()
	method, _ := grpc.MethodFromServerStream(stream)
	md, _ := metadata.FromIncomingContext(ctx)
	return proxyRPC(metadata.NewOutgoingContext(ctx, proxyMetadata(md)), stream, r.host.channel, method)
}

type processHost struct {
	*pluginHost
	bridge *grpc.ClientConn
}

func (h *processHost) Dependency(serviceName string) (grpc.ClientConnInterface, error) {
	if err := h.checkDependency(serviceName); err != nil {
		return nil, err
	}
	return processDependency{bridge: h.bridge, serviceName: serviceName, logger: h.logger}, nil
}

func (h *processHost) Providers(serviceName string) ([]sdk.Provider, error) {
	reply, err := kernelv1.NewHostBridgeServiceClient(h.bridge).ListProviders(h.ctx, &kernelv1.ListProvidersRequest{ServiceName: serviceName})
	if err != nil {
		return nil, err
	}
	providers := make([]sdk.Provider, 0, len(reply.GetProviders()))
	for _, provider := range reply.GetProviders() {
		id := provider.GetPluginId()
		providers = append(providers, sdk.Provider{
			PluginID: id, Conn: processDependency{bridge: h.bridge, serviceName: serviceName, providerID: id, logger: h.logger},
			Hook: sdk.HookPolicy{Order: provider.GetOrder(), FailurePolicy: provider.GetFailurePolicy(),
				Timeout: time.Duration(provider.GetTimeoutMs()) * time.Millisecond},
		})
	}
	return providers, nil
}

type processDependency struct {
	bridge      *grpc.ClientConn
	serviceName string
	providerID  string
	logger      *slog.Logger
}

func (d processDependency) outgoing(ctx context.Context) context.Context {
	ctx = sdk.OutgoingIdentityContext(tracecontext.OutgoingContext(ctx))
	md, _ := metadata.FromOutgoingContext(ctx)
	if md == nil {
		md = metadata.MD{}
	}
	if handles := md.Get(sdk.IdentityRequesterHandleKey); len(handles) == 1 && endedProcessRegistration(ctx, handles[0]) {
		md.Delete(sdk.IdentityRequesterHandleKey)
		if current := incomingHandle(ctx); current != "" && !endedProcessRegistration(ctx, current) {
			md.Set(sdk.IdentityRequesterHandleKey, current)
		} else {
			d.logger.WarnContext(ctx, invalidRequesterHandleWarning)
		}
	}
	md.Set(targetServiceKey, d.serviceName)
	md.Delete(targetProviderKey)
	if d.providerID != "" {
		md.Set(targetProviderKey, d.providerID)
	}
	return metadata.NewOutgoingContext(ctx, md)
}

func (d processDependency) Invoke(ctx context.Context, method string, req, resp any, opts ...grpc.CallOption) error {
	if err := validateCallOptions(opts); err != nil {
		return err
	}
	return d.bridge.Invoke(d.outgoing(ctx), method, req, resp, opts...)
}

func (d processDependency) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if err := validateCallOptions(opts); err != nil {
		return nil, err
	}
	return d.bridge.NewStream(d.outgoing(ctx), desc, method, opts...)
}
