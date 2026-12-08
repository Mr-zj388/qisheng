package proto_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/shared"
	"tmp-m2-proto/v2proxy"
)

var (
	proxyBinOnce sync.Once
	proxyBinPath string
	proxyBinErr  error
)

func buildProxyPluginBin(t *testing.T) string {
	t.Helper()
	proxyBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "m2-v2proxy-bin-*")
		if err != nil {
			proxyBinErr = err
			return
		}
		proxyBinPath = filepath.Join(dir, "proxyplugin.exe")
		cmd := exec.Command("go", "build", "-o", proxyBinPath, "./cmd/proxyplugin")
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			proxyBinErr = fmt.Errorf("go build proxyplugin: %w\n%s", err, string(out))
		}
	})
	if proxyBinErr != nil {
		t.Fatal(proxyBinErr)
	}
	return proxyBinPath
}

// 模拟宿主内的 StorageService（inprocgrpc）
type hostStorageImpl struct{}

func (hostStorageImpl) GetPaths(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	caller := ""
	if vals := md.Get("qisheng-identity-caller-id"); len(vals) > 0 {
		caller = vals[0]
	}
	return wrapperspb.String(fmt.Sprintf("/data/plugins/%s (caller=%s)", req.GetValue(), caller)), nil
}

// 模拟宿主内的插件 B（inprocgrpc）
type inprocPluginB struct{}

func (inprocPluginB) CallUnary(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	switch req.GetValue() {
	case "echo":
		md, _ := metadata.FromIncomingContext(ctx)
		reqBinHex := ""
		if vals := md.Get("qisheng-identity-requester-bin"); len(vals) > 0 {
			reqBinHex = hex.EncodeToString([]byte(vals[0]))
		}
		raw, _ := json.Marshal(map[string]any{
			"plugin_id": "pluginb-inproc",
			"md": map[string]any{
				"caller_id":   md.Get("qisheng-identity-caller-id"),
				"handle":      md.Get("qisheng-identity-requester-handle"),
				"req_bin_hex": reqBinHex,
				"request_id":  md.Get("qisheng-request-id"),
			},
		})
		return wrapperspb.String(string(raw)), nil
	case "err_detail":
		st := status.New(codes.InvalidArgument, "pluginB 业务错误")
		st, _ = st.WithDetails(&errdetails.ErrorInfo{
			Reason:   "TEST_ERR",
			Domain:   "qisheng.test",
			Metadata: map[string]string{"http_status": "422", "from": "pluginb-inproc"},
		})
		return nil, st.Err()
	default:
		return nil, status.Errorf(codes.InvalidArgument, "unknown: %s", req.GetValue())
	}
}

func (inprocPluginB) ServeTunnel(stream grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue]) error {
	count := 0
	for {
		_, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		count++
	}
	for i := 0; i < 2; i++ {
		if err := stream.Send(wrapperspb.Bytes([]byte(fmt.Sprintf("tunnel:pluginb-inproc:chunk=%d:reqCount=%d", i, count)))); err != nil {
			return err
		}
	}
	return nil
}

// hostRouter 模拟内核统一服务路由表（同时支持 inprocgrpc 和 进程外 *grpc.ClientConn）
type hostRoute struct {
	remote grpc.ClientConnInterface
	inproc *v2proxy.InprocTarget
}

type hostRouter struct {
	mu     sync.RWMutex
	routes map[string]hostRoute
}

func (r *hostRouter) registerRemote(serviceName string, target grpc.ClientConnInterface) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes[serviceName] = hostRoute{remote: target}
}

func (r *hostRouter) registerInproc(serviceName string, target *v2proxy.InprocTarget) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes[serviceName] = hostRoute{inproc: target}
}

func (r *hostRouter) resolve(fullMethod string) (hostRoute, error) {
	svc, _, ok := strings.Cut(strings.TrimPrefix(fullMethod, "/"), "/")
	if !ok {
		return hostRoute{}, status.Error(codes.InvalidArgument, "invalid method")
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	rt, ok := r.routes[svc]
	if !ok {
		return hostRoute{}, status.Errorf(codes.Unavailable, "service %s not registered", svc)
	}
	return rt, nil
}

func startProxyPlugin(t *testing.T, bin, pluginID string, router *hostRouter) (*plugin.Client, *v2proxy.ClientBundle, string) {
	t.Helper()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), "PLUGIN_ID="+pluginID)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig: v2proxy.Handshake,
		Plugins: map[string]plugin.Plugin{
			v2proxy.PluginName: &v2proxy.GRPCPlugin{},
		},
		Cmd:                 cmd,
		AllowedProtocols:    []plugin.Protocol{plugin.ProtocolGRPC},
		AutoMTLS:            true,
		GRPCBrokerMultiplex: true,
		Logger:              shared.NewSlogHCLogger(logger, "host-"+pluginID),
	})
	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		t.Fatalf("[%s] client.Client(): %v", pluginID, err)
	}
	raw, err := rpcClient.Dispense(v2proxy.PluginName)
	if err != nil {
		client.Kill()
		t.Fatalf("[%s] Dispense: %v", pluginID, err)
	}
	bundle := raw.(*v2proxy.ClientBundle)

	// 建立唯一的 Broker 回调通道（ID=1），使用透明 UnknownServiceHandler 代理回内核路由表
	var brokerSrv *grpc.Server
	var srvMu sync.Mutex
	go bundle.Broker.AcceptAndServe(1, func(opts []grpc.ServerOption) *grpc.Server {
		opts = append(opts,
			grpc.ForceServerCodecV2(v2proxy.RawOrProtoCodec{}),
			grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
				fullMethod, _ := grpc.MethodFromServerStream(stream)
				rt, err := router.resolve(fullMethod)
				if err != nil {
					return err
				}
				// 模拟内核逐跳重写 qisheng-identity-* 和透传 qisheng-request-id
				rewrite := func(ctx context.Context, inMD metadata.MD) (metadata.MD, func()) {
					out := metadata.MD{}
					if reqIDs := inMD.Get("qisheng-request-id"); len(reqIDs) > 0 {
						out.Set("qisheng-request-id", reqIDs[0])
					}
					// 内核清除插件自报的 identity 前缀，重写可信 caller-id、二进制 requester-bin 及新的一跳 handle
					out.Set("qisheng-identity-caller-id", pluginID)
					out.Set("qisheng-identity-requester-bin", string([]byte{0x08, 0x02, 0x00, 0xfe, 0xff}))
					if handles := inMD.Get("qisheng-identity-requester-handle"); len(handles) > 0 {
						out.Set("qisheng-identity-requester-handle", "hop-from-"+pluginID+":"+handles[0])
					}
					return out, nil
				}
				return v2proxy.ProxyStream(stream, fullMethod, rt.remote, rt.inproc, rewrite)
			}),
		)
		s := grpc.NewServer(opts...)
		srvMu.Lock()
		brokerSrv = s
		srvMu.Unlock()
		return s
	})

	t.Cleanup(func() {
		srvMu.Lock()
		if brokerSrv != nil {
			brokerSrv.Stop()
		}
		srvMu.Unlock()
		client.Kill()
	})

	// 经主通道调用静态控制服务 Start
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	startResp, err := bundle.Runtime.Start(ctx, wrapperspb.String("1"))
	if err != nil {
		t.Fatalf("[%s] Runtime.Start: %v", pluginID, err)
	}
	router.registerRemote(fmt.Sprintf("qisheng.%s.v1.BizService", pluginID), bundle.Conn)
	return client, bundle, startResp.GetValue()
}

func TestV2_TwoChannel_TransparentProxy_DynamicRegister_GracefulStop(t *testing.T) {
	bin := buildProxyPluginBin(t)
	t0 := time.Now()

	// 1. 宿主内建立 inprocgrpc 服务：StorageService + PluginB
	storageCh := &inprocgrpc.Channel{}
	storageCh.WithCloner(v2proxy.RawOrProtoCloner{})
	storageTarget := v2proxy.NewInprocTarget(storageCh)
	storageTarget.RegisterService(&v2proxy.StorageServiceDesc, hostStorageImpl{})

	pluginBCh := &inprocgrpc.Channel{}
	pluginBCh.WithCloner(v2proxy.RawOrProtoCloner{})
	pluginBTarget := v2proxy.NewInprocTarget(pluginBCh)
	bDesc := v2proxy.NewPluginBizServiceDesc("qisheng.pluginb.v1.BizService")
	pluginBTarget.RegisterService(&bDesc, inprocPluginB{})

	router := &hostRouter{routes: make(map[string]hostRoute)}
	router.registerInproc(v2proxy.StorageServiceDesc.ServiceName, storageTarget)
	router.registerInproc("qisheng.pluginb.v1.BizService", pluginBTarget)

	// 2. 启动进程外插件 A 和插件 C（各自在 Start 中通过 Broker 调 StorageService 并动态注册业务服务）
	_, bundleA, storageA := startProxyPlugin(t, bin, "plugina", router)
	_, _, storageC := startProxyPlugin(t, bin, "pluginc", router)
	t.Logf("Started plugina (%s) & pluginc (%s) in %v", storageA, storageC, time.Since(t0))

	if !strings.Contains(storageA, "caller=plugina") || !strings.Contains(storageC, "caller=pluginc") {
		t.Fatalf("unexpected storage caller paths: A=%q C=%q", storageA, storageC)
	}

	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"qisheng-identity-caller-id", "kernel-host",
		"qisheng-identity-requester-handle", "root-handle-99",
		"qisheng-identity-requester-bin", string([]byte{0x08, 0x01, 0x00, 0xab, 0xcd}),
		"qisheng-request-id", "req-trace-001",
	))
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	clientA := v2proxy.NewPluginBizClient(bundleA.Conn, "qisheng.plugina.v1.BizService")

	// 3. 宿主 -> 进程外插件 A：Unary + Bidi Half-Close + ErrorInfo
	echoA, err := clientA.CallUnary(ctx, wrapperspb.String("echo"))
	if err != nil {
		t.Fatalf("Host -> A Unary echo: %v", err)
	}
	if !strings.Contains(echoA.GetValue(), `"080100abcd"`) || !strings.Contains(echoA.GetValue(), `"req-trace-001"`) {
		t.Fatalf("Host -> A metadata mismatch: %s", echoA.GetValue())
	}

	stA, err := clientA.ServeTunnel(ctx)
	if err != nil {
		t.Fatalf("Host -> A Bidi open: %v", err)
	}
	_ = stA.Send(wrapperspb.Bytes([]byte("req-1")))
	_ = stA.Send(wrapperspb.Bytes([]byte("req-2")))
	_ = stA.CloseSend()
	var aChunks []string
	for {
		m, err := stA.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("Host -> A Bidi recv: %v", err)
		}
		aChunks = append(aChunks, string(m.GetValue()))
	}
	if len(aChunks) != 2 || !strings.Contains(aChunks[0], "reqCount=2") {
		t.Fatalf("Host -> A Bidi unexpected chunks: %v", aChunks)
	}

	_, errA := clientA.CallUnary(ctx, wrapperspb.String("err_detail"))
	stErrA, _ := status.FromError(errA)
	if stErrA.Code() != codes.InvalidArgument || len(stErrA.Details()) != 1 {
		t.Fatalf("Host -> A ErrorInfo missing: code=%s details=%v", stErrA.Code(), stErrA.Details())
	}
	eiA := stErrA.Details()[0].(*errdetails.ErrorInfo)
	if eiA.GetReason() != "TEST_ERR" || eiA.GetMetadata()["http_status"] != "422" {
		t.Fatalf("Host -> A ErrorInfo mismatch: %+v", eiA)
	}
	t.Logf("Host -> PluginA (Unary + Bidi half-close + ErrorInfo + metadata) verified OK")

	// 4. 进程外插件 A -> Broker 透明代理 -> 宿主内插件 B (inprocgrpc) & 另一进程外插件 C
	for _, cmd := range []string{"call_inproc_b", "call_remote_c"} {
		resp, err := clientA.CallUnary(ctx, wrapperspb.String(cmd))
		if err != nil {
			t.Fatalf("A -> %s failed: %v", cmd, err)
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(resp.GetValue()), &out); err != nil {
			t.Fatalf("unmarshal %s: %v", cmd, err)
		}
		if out["err_code"] != "InvalidArgument" || out["err_reason"] != "TEST_ERR" || out["err_http"] != "422" {
			t.Fatalf("%s ErrorInfo propagation failed: %s", cmd, resp.GetValue())
		}
		chunks := out["bidi_chunks"].([]any)
		if len(chunks) != 2 || !strings.Contains(chunks[0].(string), "reqCount=3") {
			t.Fatalf("%s Bidi half-close failed: %v", cmd, chunks)
		}
		unaryEcho := out["unary_echo"].(map[string]any)
		md := unaryEcho["md"].(map[string]any)
		if md["req_bin_hex"] != "080200feff" ||
			md["caller_id"].([]any)[0] != "plugina" ||
			md["request_id"].([]any)[0] != "req-trace-001" ||
			md["handle"].([]any)[0] != "hop-from-plugina:root-handle-99" {
			t.Fatalf("%s metadata rewrite/propagation mismatch: %s", cmd, resp.GetValue())
		}
		t.Logf("PluginA -> Broker Proxy -> %s verified OK (Unary + Bidi half-close + ErrorInfo + rewritten identity/request-id)", cmd)
	}

	// 5. 优雅 Stop：在途 RPC 排空后才返回，同时拒绝新 RPC
	inflightDone := make(chan string, 1)
	go func() {
		r, err := clientA.CallUnary(ctx, wrapperspb.String("slow_inflight"))
		if err != nil {
			inflightDone <- "ERR:" + err.Error()
			return
		}
		inflightDone <- r.GetValue()
	}()
	time.Sleep(40 * time.Millisecond)

	stopStart := time.Now()
	stopResp, err := bundleA.Runtime.Stop(ctx, wrapperspb.String(""))
	stopElapsed := time.Since(stopStart)
	if err != nil || stopResp.GetValue() != "stopped-cleanly" {
		t.Fatalf("Runtime.Stop failed: resp=%v err=%v", stopResp, err)
	}
	inflightRes := <-inflightDone
	if inflightRes != "slow-finished:plugina" {
		t.Fatalf("in-flight RPC was not drained cleanly: %s", inflightRes)
	}
	if stopElapsed < 100*time.Millisecond {
		t.Fatalf("Stop returned too early (%v), did not wait for in-flight RPC", stopElapsed)
	}
	// Stop 之后新发起的业务 RPC 应被拒绝
	if _, err := clientA.CallUnary(ctx, wrapperspb.String("echo")); status.Code(err) != codes.Canceled {
		t.Fatalf("expected Canceled after Stop, got: %v", err)
	}
	t.Logf("Graceful Stop drained in-flight RPC in %v and rejected subsequent RPCs OK", stopElapsed)
}
