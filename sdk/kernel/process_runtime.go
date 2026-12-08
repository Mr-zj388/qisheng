package kernel

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/hashicorp/go-hclog"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const processPluginName = "qisheng"
const hostBridgeID = 1

var processHandshake = goplugin.HandshakeConfig{
	ProtocolVersion:  1,
	MagicCookieKey:   "QISHENG_PLUGIN_HANDSHAKE",
	MagicCookieValue: "qisheng",
}

// ProcessCommand 指定进程外插件命令。每次启动都会重新创建该命令。
type ProcessCommand struct {
	Path string
	Args []string
}

type pluginRuntime interface {
	start(context.Context) error
	connection() grpc.ClientConnInterface
	stop(context.Context) error
}

func newPluginRuntime(p *pluginInstance, host *pluginHost, cancel context.CancelFunc) pluginRuntime {
	if p.process.Path != "" {
		return &processRuntime{host: host, command: p.process, timeout: p.timeout, releaseHost: sync.OnceFunc(func() {
			cancel()
			host.services.requesters.revokeInstance(host.instanceID, host.logger)
		})}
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

type processRuntime struct {
	host        *pluginHost
	command     ProcessCommand
	timeout     time.Duration
	releaseHost func()
	client      *goplugin.Client
	terminate   context.CancelFunc
	conn        *grpc.ClientConn
}

func (r *processRuntime) start(ctx context.Context) error {
	processCtx, terminate := context.WithCancel(context.Background())
	r.terminate = terminate
	cmd := exec.CommandContext(processCtx, r.command.Path, r.command.Args...)
	r.client = goplugin.NewClient(&goplugin.ClientConfig{
		HandshakeConfig: processHandshake,
		Plugins:         goplugin.PluginSet{processPluginName: &processTransport{host: r.host}},
		Cmd:             cmd, AllowedProtocols: []goplugin.Protocol{goplugin.ProtocolGRPC},
		AutoMTLS: true, GRPCBrokerMultiplex: true, StartTimeout: r.timeout, Logger: hclog.NewNullLogger(),
		GRPCDialOptions: []grpc.DialOption{grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(maxMessageBytes), grpc.MaxCallSendMsgSize(maxMessageBytes))},
	})
	// 启动握手没有 Context 参数。只在握手期间把启动取消绑定到命令。
	stopTerminating := context.AfterFunc(ctx, terminate)
	protocol, err := r.client.Client()
	stopTerminating()
	if err != nil {
		return fmt.Errorf("连接进程外插件: %w", err)
	}
	value, err := protocol.Dispense(processPluginName)
	if err != nil {
		return fmt.Errorf("建立进程外插件通道: %w", err)
	}
	r.conn = value.(*grpc.ClientConn)
	_, err = kernelv1.NewPluginRuntimeServiceClient(r.conn).Start(ctx, &kernelv1.PluginRuntimeServiceStartRequest{
		PluginId: r.host.id, ConfigJson: r.host.config,
	})
	return err
}

func (r *processRuntime) connection() grpc.ClientConnInterface { return r.conn }

func (r *processRuntime) stop(ctx context.Context) error {
	if r.client == nil {
		r.releaseHost()
		return nil
	}
	stopTerminating := context.AfterFunc(ctx, func() {
		r.releaseHost()
		r.terminate()
	})
	defer stopTerminating()
	defer r.terminate()
	defer r.client.Kill()
	defer r.releaseHost()
	if r.conn == nil {
		return nil
	}
	_, err := kernelv1.NewPluginRuntimeServiceClient(r.conn).Stop(ctx, &kernelv1.PluginRuntimeServiceStopRequest{})
	return err
}

type processTransport struct {
	goplugin.NetRPCUnsupportedPlugin
	host   *pluginHost
	server *pluginRuntimeServer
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
		server := proxyServer(options, bridge.forward)
		kernelv1.RegisterHostBridgeServiceServer(server, bridge)
		return server
	})
	return conn, nil
}

type hostBridge struct {
	kernelv1.UnimplementedHostBridgeServiceServer
	host *pluginHost
}

func (b *hostBridge) ReportFailure(_ context.Context, req *kernelv1.ReportFailureRequest) (*kernelv1.ReportFailureResponse, error) {
	b.host.fail(errors.New(req.GetReason()))
	return &kernelv1.ReportFailureResponse{}, nil
}

func (b *hostBridge) forward(_ any, stream grpc.ServerStream) error {
	ctx := stream.Context()
	md, _ := metadata.FromIncomingContext(ctx)
	targets := md.Get(targetServiceKey)
	if len(targets) != 1 || targets[0] == "" {
		return status.Error(codes.InvalidArgument, "回调必须指定一个目标服务")
	}
	service := targets[0]
	if err := b.host.checkDependency(service); err != nil {
		return err
	}
	method, _ := grpc.MethodFromServerStream(stream)
	conn := serviceConn{services: b.host.services, caller: b.host, serviceName: service}
	provider, err := conn.resolve(ctx, method)
	if err != nil {
		return err
	}
	md.Delete(targetServiceKey)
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
