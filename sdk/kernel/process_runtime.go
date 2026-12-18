package kernel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

const processPluginName = "qisheng"
const hostBridgeID = 1
const stdioMarkerWrittenKey = "qisheng-stdio-marker-written"
const processExitObservationTimeout = 250 * time.Millisecond

var errUnexpectedProcessExit = errors.New("进程外插件意外退出")
var errHostBridgeDisconnected = errors.New("进程外插件的宿主回调通道断开")

var processHandshake = goplugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "QISHENG_PLUGIN_HANDSHAKE",
	MagicCookieValue: "qisheng",
}

// ProcessCommand 指定进程外插件命令。每次启动都会重新创建该命令。
type ProcessCommand struct {
	Path string
	Args []string
	// Env 以 KEY=value 覆盖子进程继承的环境，go-plugin 注入的变量优先。
	Env []string
}

type pluginRuntime interface {
	start(context.Context) error
	connection() grpc.ClientConnInterface
	pid() uint32
	stop(context.Context) error
}

func newPluginRuntime(p *pluginInstance, host *pluginHost, cancel context.CancelFunc) pluginRuntime {
	if p.process.Path != "" {
		bridgeCtx, disconnect := context.WithCancel(host.ctx)
		host.ctx = bridgeCtx
		disconnectHost := sync.OnceFunc(func() {
			disconnect()
			host.closeSubscriptions()
			host.services.requesters.revokeInstance(host.instanceID, host.logger)
		})
		return &processRuntime{
			host: host, command: p.process, timeout: p.timeout, disconnectHost: disconnectHost,
			releaseHost: func() {
				cancel()
				disconnectHost()
			},
		}
	}
	return localRuntime{plugin: p.plugin, host: host}
}

type localRuntime struct {
	plugin sdk.Plugin
	host   *pluginHost
}

func (r localRuntime) start(context.Context) error          { return r.plugin.Start(r.host.ctx, r.host) }
func (r localRuntime) connection() grpc.ClientConnInterface { return r.host.channel }
func (r localRuntime) stop(context.Context) error           { return r.host.stop() }

func (r localRuntime) pid() uint32 {
	if plugin, ok := r.plugin.(processPlugin); ok {
		return plugin.PID()
	}
	return 0
}

type processRuntime struct {
	host           *pluginHost
	command        ProcessCommand
	timeout        time.Duration
	disconnectHost func()
	releaseHost    func()
	process        *processRunner
	output         *processOutput
	client         *goplugin.Client
	terminate      context.CancelFunc
	stopWatching   func()
	conn           *grpc.ClientConn
	callsMu        sync.Mutex
	activeCalls    int
	drained        chan struct{}
}

func (r *processRuntime) start(ctx context.Context) (startErr error) {
	processCtx, terminate := context.WithCancel(context.Background())
	r.terminate = terminate
	r.output = newProcessOutput(r.host.logger)
	defer func() {
		if startErr == nil || r.process == nil || r.process.exited == nil {
			return
		}
		// 启动 RPC 可能先收到 EOF，随后 Wait 才确认子进程退出。
		// 插件明确返回的业务错误直接上报，连接失败则限时收集诊断。
		if r.conn != nil && status.Code(startErr) != codes.Unavailable {
			return
		}
		r.awaitProcessExit(ctx)
		startErr = r.output.withCrashTail(startErr)
	}()
	bridgeDone := make(chan struct{})
	bridgeClosed := sync.OnceFunc(func() {
		r.disconnectHost()
		close(bridgeDone)
	})
	r.client = goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig: processHandshake,
		Plugins:         goplugin.PluginSet{processPluginName: &processTransport{host: r.host, bridgeClosed: bridgeClosed}},
		SkipHostEnv:     true,
		RunnerFunc: func(_ hclog.Logger, spec *exec.Cmd, socketDir string) (runner.Runner, error) {
			cmd := exec.Command(r.command.Path, r.command.Args...)
			// 将握手、AutoMTLS 和套接字配置放在最后，它们必须优先于调用方覆盖项。
			cmd.Env = append(os.Environ(), r.command.Env...)
			cmd.Env = append(cmd.Env, spec.Env...)
			cmd.Stdin = spec.Stdin
			r.process = &processRunner{cmd: cmd, processCtx: processCtx, socketDir: socketDir, output: r.output, logger: r.host.logger}
			return r.process, nil
		},
		AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		// 传输日志器可能直接记录原始 stderr 片段；插件日志只经过独立的清洗路径。
		AutoMTLS: true, GRPCBrokerMultiplex: true, StartTimeout: r.timeout, Logger: silentProcessLogger{hclog.NewNullLogger()},
		SyncStdout: r.output.stdout, SyncStderr: r.output.stderr, Stderr: r.output.nativeStderr,
		GRPCDialOptions: []grpc.DialOption{grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxMessageBytes), grpc.MaxCallSendMsgSize(maxMessageBytes))},
	})
	// 在 go-plugin 握手和建流期间，把启动取消绑定到进程树。
	stopTerminating := context.AfterFunc(ctx, terminate)
	protocol, err := r.client.Client()
	stopTerminating()
	if ctx.Err() != nil {
		terminate()
		return ctx.Err()
	}
	if err != nil {
		return fmt.Errorf("连接进程外插件: %w", err)
	}
	value, err := protocol.Dispense(processPluginName)
	if err != nil {
		return fmt.Errorf("建立进程外插件通道: %w", err)
	}
	r.conn = value.(*grpc.ClientConn)
	if _, err := kernelv1.NewPluginRuntimeServiceClient(r.conn).StartPlugin(ctx, &kernelv1.StartPluginRequest{
		PluginId: r.host.id, ConfigJson: r.host.config,
	}); err != nil {
		return err
	}
	r.watchProcess(processCtx, bridgeDone)
	return nil
}

func (r *processRuntime) awaitProcessExit(ctx context.Context) bool {
	if r.process == nil || r.process.exited == nil {
		return false
	}
	timer := time.NewTimer(processExitObservationTimeout)
	defer timer.Stop()
	select {
	case <-r.process.exited:
		return true
	case <-ctx.Done():
	case <-timer.C:
	}
	return false
}

func (r *processRuntime) watchProcess(processCtx context.Context, bridgeDone <-chan struct{}) {
	ctx, cancel := context.WithCancel(processCtx)
	done := make(chan struct{})
	r.stopWatching = func() {
		cancel()
		<-done
	}
	go func() {
		defer close(done)
		defer cancel()
		select {
		case <-ctx.Done():
			return
		case <-bridgeDone:
			// 通道断开也可能是进程退出的先兆，优先报告有 stderr 诊断的退出。
			if !r.awaitProcessExit(ctx) {
				if ctx.Err() == nil {
					r.host.fail(errHostBridgeDisconnected)
				}
				return
			}
		case <-r.process.exited:
		}
		if ctx.Err() != nil {
			return
		}
		r.disconnectHost()
		// runner 写入 Wait 的结果后才关闭 exited。
		cause := errUnexpectedProcessExit
		if r.process.waitErr != nil {
			cause = fmt.Errorf("%w: %w", cause, r.process.waitErr)
		}
		if cause := r.output.withCrashTail(cause); ctx.Err() == nil {
			r.host.fail(cause)
		}
	}()
}

func (r *processRuntime) connection() grpc.ClientConnInterface { return r }
func (r *processRuntime) pid() uint32                          { return uint32(r.process.cmd.Process.Pid) }

func (r *processRuntime) Invoke(ctx context.Context, method string, req, resp any, opts ...grpc.CallOption) error {
	if !r.beginCall() {
		return status.Error(codes.Unavailable, "进程外插件正在卸载")
	}
	defer r.endCall()
	return r.conn.Invoke(ctx, method, req, resp, opts...)
}

func (r *processRuntime) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if !r.beginCall() {
		return nil, status.Error(codes.Unavailable, "进程外插件正在卸载")
	}
	// 由宿主的 gRPC 客户端报告最终状态已读取，或该调用已取消。
	opts = append([]grpc.CallOption{grpc.OnFinish(func(error) { r.endCall() })}, opts...)
	return r.conn.NewStream(ctx, desc, method, opts...)
}

func (r *processRuntime) beginCall() bool {
	r.callsMu.Lock()
	defer r.callsMu.Unlock()
	if r.drained != nil {
		return false
	}
	r.activeCalls++
	return true
}

func (r *processRuntime) endCall() {
	r.callsMu.Lock()
	defer r.callsMu.Unlock()
	r.activeCalls--
	if r.activeCalls == 0 && r.drained != nil {
		close(r.drained)
	}
}

func (r *processRuntime) stop(ctx context.Context) error {
	// 在发送停止 RPC 或终止进程之前回收监听协程。
	if r.stopWatching != nil {
		r.stopWatching()
	}
	if r.client == nil {
		r.releaseHost()
		return nil
	}
	forceStop := sync.OnceFunc(func() {
		r.releaseHost()
		if r.process != nil && r.process.exited != nil {
			if err := r.process.Kill(context.Background()); err != nil {
				r.host.logger.Error("强制停止进程外插件", "error", err)
			} else {
				<-r.process.exited
			}
		}
		r.terminate()
	})
	stopTerminating := context.AfterFunc(ctx, forceStop)
	defer stopTerminating()
	defer r.terminate()
	defer func() {
		r.releaseHost()
		if ctx.Err() != nil {
			forceStop()
		}
		// 超时时已终止进程树，go-plugin 可读完管道并完成连接清理。
		r.client.Kill()
		r.output.stdout.finish()
		r.output.stderr.finish()
		r.output.nativeStderr.finish()
	}()
	if r.conn == nil {
		forceStop()
		return nil
	}
	select {
	case <-r.process.exited:
		return nil
	default:
	}
	r.callsMu.Lock()
	r.drained = make(chan struct{})
	if r.activeCalls == 0 {
		close(r.drained)
	}
	r.callsMu.Unlock()
	var trailer metadata.MD
	_, err := kernelv1.NewPluginRuntimeServiceClient(r.conn).StopPlugin(ctx,
		&kernelv1.StopPluginRequest{StdioMarker: r.output.marker}, grpc.Trailer(&trailer))
	// 旧版插件没有输出确认尾字段。新版插件即使报告清理错误，也先排空已写入的输出。
	if len(trailer.Get(stdioMarkerWrittenKey)) != 0 {
		for _, drained := range []<-chan struct{}{r.output.stdout.drained, r.output.stderr.drained} {
			select {
			case <-drained:
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			}
		}
	}
	// Stop 确认只意味着插件完成了清理，仍可能有业务响应因流控滞留在网络上。
	select {
	case <-r.drained:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
}

type processTransport struct {
	goplugin.NetRPCUnsupportedPlugin
	host         *pluginHost
	server       *pluginRuntimeServer
	bridgeClosed func()
}

func (p *processTransport) GRPCServer(broker *goplugin.GRPCBroker, server *grpc.Server) error {
	p.server.broker = broker
	kernelv1.RegisterPluginRuntimeServiceServer(server, p.server)
	return nil
}

func (p *processTransport) GRPCClient(_ context.Context, broker *goplugin.GRPCBroker, conn *grpc.ClientConn) (any, error) {
	// 先建立主通道，再只启动一次 AcceptAndServe。插件在 Start 中 Dial。
	bridge := &hostBridge{host: p.host}
	go broker.AcceptAndServe(hostBridgeID, func(options []grpc.ServerOption) *grpc.Server {
		options = append(options, grpc.StatsHandler(bridgeConnectionStats{disconnect: p.bridgeClosed}))
		server := proxyServer(options, bridge.forward, eventBridgeMessageBytes)
		kernelv1.RegisterHostBridgeServiceServer(server, bridge)
		return server
	})
	return conn, nil
}

// 回调通道与本次插件实例绑定。通道断开立即撤销该实例的宿主权限。
type bridgeConnectionStats struct {
	disconnect func()
}

func (bridgeConnectionStats) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context {
	return ctx
}

func (bridgeConnectionStats) HandleRPC(context.Context, stats.RPCStats) {}

func (bridgeConnectionStats) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context {
	return ctx
}

func (s bridgeConnectionStats) HandleConn(_ context.Context, event stats.ConnStats) {
	if _, ended := event.(*stats.ConnEnd); ended {
		s.disconnect()
	}
}

type hostBridge struct {
	kernelv1.UnimplementedHostBridgeServiceServer
	host *pluginHost

	eventMu      sync.Mutex
	eventSubs    map[uint64]*eventSubscription
	nextEventSub uint64
}

func (b *hostBridge) ReportFailure(_ context.Context, req *kernelv1.ReportFailureRequest) (*kernelv1.ReportFailureResponse, error) {
	b.host.fail(errors.New(req.GetReason()))
	return &kernelv1.ReportFailureResponse{}, nil
}

func (b *hostBridge) ListProviders(_ context.Context, req *kernelv1.ListProvidersRequest) (*kernelv1.ListProvidersResponse, error) {
	providers, err := b.host.Providers(req.GetServiceName())
	if err != nil {
		return nil, err
	}
	result := &kernelv1.ListProvidersResponse{Providers: make([]*kernelv1.ExtensionProvider, 0, len(providers))}
	for _, provider := range providers {
		result.Providers = append(result.Providers, &kernelv1.ExtensionProvider{
			PluginId: provider.PluginID, Order: provider.Hook.Order, FailurePolicy: provider.Hook.FailurePolicy,
			TimeoutMs: provider.Hook.Timeout.Milliseconds(),
		})
	}
	return result, nil
}

func (b *hostBridge) forward(_ any, stream grpc.ServerStream) error {
	ctx := stream.Context()
	md, _ := metadata.FromIncomingContext(ctx)
	targets := md.Get(targetServiceKey)
	if len(targets) != 1 || targets[0] == "" {
		return status.Error(codes.InvalidArgument, "回调必须指定一个目标服务")
	}
	service := targets[0]
	conn := serviceConn{services: b.host.services, caller: b.host, serviceName: service}
	switch providers := md.Get(targetProviderKey); len(providers) {
	case 0:
		if err := b.host.checkDependency(service); err != nil {
			return err
		}
	case 1:
		if providers[0] == "" {
			return status.Error(codes.InvalidArgument, "扩展点提供方不能为空")
		}
		if err := b.host.checkProviders(service); err != nil {
			return err
		}
		conn.providerID = providers[0]
	default:
		return status.Error(codes.InvalidArgument, "回调只能指定一个扩展点提供方")
	}
	method, _ := grpc.MethodFromServerStream(stream)
	provider, err := conn.resolve(ctx, method)
	if err != nil {
		return err
	}
	md.Delete(targetServiceKey)
	md.Delete(targetProviderKey)
	ctx = metadata.NewOutgoingContext(ctx, proxyMetadata(md))
	ctx, finish := conn.bindCall(ctx, provider)
	defer finish()
	ctx, revoke, err := conn.prepareOutboundIdentity(ctx, provider)
	if err != nil {
		return err
	}
	defer revoke()
	return proxyRPC(ctx, stream, provider.channel, method)
}
