package kernel_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var (
	probeService     = testv1.ProbeService_ServiceDesc.ServiceName
	targetService    = testv1.TargetService_ServiceDesc.ServiceName
	extensionService = testv1.ProbeExtensionService_ServiceDesc.ServiceName
	invalidProbe     = errs.New("PROBE_REJECTED", http.StatusUnprocessableEntity, codes.InvalidArgument, "测试请求无效")
)

type probe struct {
	testv1.UnimplementedProbeServiceServer
	target         testv1.TargetServiceClient
	forwardContext func(context.Context) context.Context
}

func (p probe) Exchange(ctx context.Context, req *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	switch req.GetAction() {
	case "panic":
		panic("测试 panic 细节")
	case "unexpected":
		return nil, errors.New("测试内部错误细节")
	case "invalid":
		return nil, fmt.Errorf("测试业务错误包装: %w", invalidProbe)
	}
	if size := req.GetResponseSizeBytes(); size > 0 {
		return &testv1.ExchangeResponse{Payload: make([]byte, size)}, nil
	}
	resp := &testv1.ExchangeResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx)}
	if p.target != nil {
		if p.forwardContext != nil {
			ctx = p.forwardContext(ctx)
		}
		result, err := p.target.Identify(ctx, &testv1.IdentifyRequest{})
		if err != nil {
			return nil, err
		}
		resp.ForwardedCallerId = result.GetCallerId()
		resp.ForwardedRequester = result.GetRequester()
	}
	return resp, nil
}

func (probe) Tunnel(stream grpc.BidiStreamingServer[testv1.TunnelRequest, testv1.TunnelResponse]) error {
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		switch req.GetAction() {
		case "panic":
			panic("测试流式 panic 细节")
		case "invalid":
			return invalidProbe
		}
		if size := req.GetResponseSizeBytes(); size > 0 {
			err = stream.Send(&testv1.TunnelResponse{Payload: make([]byte, size)})
		} else {
			err = stream.Send(&testv1.TunnelResponse{
				CallerId: sdk.CallerID(stream.Context()), Requester: sdk.Requester(stream.Context()),
			})
		}
		if err != nil {
			return err
		}
	}
}

type target struct {
	testv1.UnimplementedTargetServiceServer
}

func (target) Identify(ctx context.Context, _ *testv1.IdentifyRequest) (*testv1.IdentifyResponse, error) {
	return &testv1.IdentifyResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx)}, nil
}

type extension struct {
	testv1.UnimplementedProbeExtensionServiceServer
	id string
}

func (p extension) Inspect(ctx context.Context, _ *testv1.InspectRequest) (*testv1.InspectResponse, error) {
	return &testv1.InspectResponse{ProviderId: p.id, CallerId: sdk.CallerID(ctx)}, nil
}

func TestServiceDependencies(t *testing.T) {
	var conn grpc.ClientConnInterface
	called := make(chan struct{})
	caller := testPlugin{id: "caller", optionalDependencies: []string{probeService}, start: func(ctx context.Context, host sdk.Host) error {
		defer close(called)
		var err error
		conn, err = host.Dependency(probeService)
		if err != nil {
			return err
		}
		_, err = testv1.NewProbeServiceClient(conn).Exchange(ctx, &testv1.ExchangeRequest{})
		assertRPCError(t, err, "SERVICE_UNAVAILABLE", codes.Unavailable, http.StatusServiceUnavailable, "没有就绪")
		if denied, err := host.Dependency(targetService); denied != nil || err == nil {
			t.Errorf("未声明的服务返回了连接 %v，错误 %v", denied, err)
		} else {
			assertRPCError(t, err, "SERVICE_DEPENDENCY_UNDECLARED", codes.PermissionDenied, http.StatusForbidden, targetService)
		}
		if providers, err := host.Providers(extensionService); providers != nil || err == nil {
			t.Errorf("未声明的扩展点返回了提供方 %v，错误 %v", providers, err)
		} else {
			assertRPCError(t, err, "SERVICE_DEPENDENCY_UNDECLARED", codes.PermissionDenied, http.StatusForbidden, extensionService)
		}
		return nil
	}}
	provider := testPlugin{id: "provider", provides: []string{probeService, targetService}, start: func(ctx context.Context, host sdk.Host) error {
		select {
		case <-called:
		case <-ctx.Done():
			return ctx.Err()
		}
		testv1.RegisterProbeServiceServer(host, probe{})
		testv1.RegisterTargetServiceServer(host, target{})
		return nil
	}}
	startTestPlugins(t, caller, provider)

	resp, err := testv1.NewProbeServiceClient(conn).Exchange(t.Context(), &testv1.ExchangeRequest{})
	if err != nil || resp.GetCallerId() != "caller" {
		t.Fatalf("复用提供方就绪前取得的连接，得到 %v，错误 %v", resp, err)
	}
	_, err = testv1.NewTargetServiceClient(conn).Identify(t.Context(), &testv1.IdentifyRequest{})
	assertRPCError(t, err, "SERVICE_CONNECTION_MISMATCH", codes.PermissionDenied, http.StatusForbidden, targetService)
	if err := conn.Invoke(t.Context(), probeService, nil, nil); status.Code(err) != codes.InvalidArgument {
		t.Errorf("无效方法名应返回 InvalidArgument，实际为 %v", err)
	}
}

type forgedContext struct{ context.Context }

func (forgedContext) Value(any) any { return "impostor" }

func TestServiceCallerIdentity(t *testing.T) {
	final := testPlugin{id: "final", provides: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
		testv1.RegisterTargetServiceServer(host, target{})
		return nil
	}}
	relay := testPlugin{id: "relay", provides: []string{probeService}, dependencies: []string{targetService},
		start: func(_ context.Context, host sdk.Host) error {
			conn, err := host.Dependency(targetService)
			if err != nil {
				return err
			}
			testv1.RegisterProbeServiceServer(host, probe{target: testv1.NewTargetServiceClient(conn)})
			return nil
		}}
	client := startProbeClient(t, final, relay)
	fake := metadata.Pairs("caller-id", "impostor", "caller_id", "impostor", "x-plugin-id", "impostor",
		"requester-kind", "user", "requester-client", "browser")
	ctx := metadata.NewOutgoingContext(metadata.NewIncomingContext(forgedContext{t.Context()}, fake), fake)
	resp, err := client.Exchange(ctx, &testv1.ExchangeRequest{})
	if err != nil || resp.GetCallerId() != "caller" || resp.GetForwardedCallerId() != "relay" {
		t.Fatalf("调用链的身份应为 caller → relay，得到 %v，错误 %v", resp, err)
	}
	assertRequester(t, resp.GetRequester(), sdk.Requester(context.Background()))
	assertRequester(t, resp.GetForwardedRequester(), sdk.Requester(context.Background()))
	stream, err := client.Tunnel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&testv1.TunnelRequest{}); err != nil {
		t.Fatal(err)
	}
	got, err := stream.Recv()
	if err != nil || got.GetCallerId() != "caller" {
		t.Fatalf("流式调用方应为 caller，得到 %v，错误 %v", got, err)
	}
	closeTunnel(t, stream)
}

func TestServiceRegistrationMatchesManifest(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provides []string
		register int
		want     string
	}{
		{name: "未声明", register: 1, want: "注册了清单未声明的服务"},
		{name: "未注册", provides: []string{probeService}, want: "但启动时未注册"},
		{name: "重复注册", provides: []string{probeService}, register: 2, want: "重复注册服务"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleaned := false
			plugin := testPlugin{id: "provider", provides: tc.provides, start: func(_ context.Context, host sdk.Host) error {
				host.Defer(func() error {
					cleaned = true
					return nil
				})
				for range tc.register {
					testv1.RegisterProbeServiceServer(host, probe{})
				}
				return nil
			}}
			err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"provider"}}, plugin)
			if err == nil || !strings.Contains(err.Error(), tc.want) ||
				!strings.Contains(err.Error(), probeService) || !strings.Contains(err.Error(), "provider") || !cleaned {
				t.Fatalf("应报告插件和服务并清理实例，实际错误 %v，已清理 %v", err, cleaned)
			}
		})
	}
}

type requestProbe struct {
	testv1.UnimplementedProbeServiceServer
	received chan<- string
}

func (p requestProbe) Exchange(_ context.Context, req *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	p.received <- string(req.GetPayload())
	return &testv1.ExchangeResponse{}, nil
}

func TestUnaryRequestSnapshotAfterCancel(t *testing.T) {
	waitCtx, stopWaiting := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopWaiting()
	beforeDecode := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	received := make(chan string, 1)
	provider := testPlugin{id: "provider", provides: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		desc := testv1.ProbeService_ServiceDesc
		desc.Methods = slices.Clone(desc.Methods)
		handle := desc.Methods[0].Handler
		// 让生成的处理函数在收到取消之后才解码请求。
		desc.Methods[0].Handler = func(srv any, ctx context.Context, decode func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			close(beforeDecode)
			<-release
			return handle(srv, ctx, decode, interceptor)
		}
		host.RegisterService(&desc, requestProbe{received: received})
		return nil
	}}
	client := startProbeClient(t, provider)
	callCtx, cancel := context.WithCancel(waitCtx)
	defer cancel()
	req := &testv1.ExchangeRequest{Payload: []byte("before")}
	done := make(chan error, 1)
	go func() {
		_, err := client.Exchange(callCtx, req)
		done <- err
	}()
	select {
	case <-beforeDecode:
	case <-waitCtx.Done():
		t.Fatal("服务端未到达解码屏障")
	}
	cancel()
	select {
	case err := <-done:
		if status.Code(err) != codes.Canceled {
			t.Fatalf("取消后应返回 Canceled，实际为 %v", err)
		}
	case <-waitCtx.Done():
		t.Fatal("服务端仍在等待解码时，取消的调用未返回")
	}

	req.Payload[0] = 'X'
	unblock()
	select {
	case got := <-received:
		if got != "before" {
			t.Errorf("服务端读取到 %q，期望调用取消前的内容 %q", got, "before")
		}
	case <-waitCtx.Done():
		t.Fatal("服务端未读取请求")
	}
}

func TestServiceMessageSize(t *testing.T) {
	const limit = 4 * 1024 * 1024
	// bytes 字段在此大小上的编码开销为一个标签字节加四个长度字节。
	const payloadAtLimit = limit - 5
	client := startProbeClient(t, probeProvider())
	for _, size := range []int{payloadAtLimit, payloadAtLimit + 1} {
		req := &testv1.ExchangeRequest{Payload: make([]byte, size)}
		_, err := client.Exchange(t.Context(), req)
		checkSizeResult(t, size, payloadAtLimit, err, "请求")
		resp, err := client.Exchange(t.Context(), &testv1.ExchangeRequest{ResponseSizeBytes: int32(size)})
		checkSizeResult(t, size, payloadAtLimit, err, "响应")
		if size == payloadAtLimit && len(resp.GetPayload()) != size {
			t.Errorf("一元响应应包含 %d 字节数据，得到 %d", size, len(resp.GetPayload()))
		}
	}
	t.Run("流式请求", func(t *testing.T) {
		stream, err := client.Tunnel(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		send := func(size int) error { return stream.Send(&testv1.TunnelRequest{Payload: make([]byte, size)}) }
		for range 2 {
			checkSizeResult(t, payloadAtLimit, payloadAtLimit, send(payloadAtLimit), "请求")
			if _, err := stream.Recv(); err != nil {
				t.Fatal(err)
			}
		}
		checkSizeResult(t, payloadAtLimit+1, payloadAtLimit, send(payloadAtLimit+1), "请求")
	})
	t.Run("流式响应", func(t *testing.T) {
		stream, err := client.Tunnel(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, size := range []int{payloadAtLimit, payloadAtLimit + 1} {
			if err := stream.Send(&testv1.TunnelRequest{ResponseSizeBytes: int32(size)}); err != nil {
				t.Fatal(err)
			}
			resp, err := stream.Recv()
			checkSizeResult(t, size, payloadAtLimit, err, "响应")
			if size == payloadAtLimit && len(resp.GetPayload()) != size {
				t.Errorf("流式响应应包含 %d 字节数据，得到 %d", size, len(resp.GetPayload()))
			}
		}
	})
}

func TestExtensionProviders(t *testing.T) {
	var host sdk.Host
	var callerCtx context.Context
	queried := make(chan struct{})
	caller := testPlugin{id: "caller", dependencies: []string{extensionService}, start: func(ctx context.Context, h sdk.Host) error {
		defer close(queried)
		host = h
		callerCtx = ctx
		list, err := h.Providers(extensionService)
		if err != nil || len(list) != 0 {
			t.Errorf("提供方未就绪时应返回空列表，实际为 %v，错误 %v", list, err)
		}
		if _, err := h.Dependency(extensionService); status.Code(err) != codes.FailedPrecondition {
			t.Errorf("扩展点应通过 Providers 读取，错误 %v", err)
		}
		return nil
	}}
	plugins := []sdk.Plugin{caller}
	for _, id := range []string{"second", "first"} {
		plugins = append(plugins, testPlugin{id: id, provides: []string{extensionService}, start: func(ctx context.Context, h sdk.Host) error {
			select {
			case <-queried:
			case <-ctx.Done():
				return ctx.Err()
			}
			testv1.RegisterProbeExtensionServiceServer(h, extension{id: id})
			h.Defer(func() error {
				if callerCtx.Err() != nil {
					return errors.New("卸载扩展点提供方时使用方应仍可运行")
				}
				providers, err := host.Providers(extensionService)
				if err != nil {
					return err
				}
				for _, provider := range providers {
					if provider.PluginID == id {
						return fmt.Errorf("已撤下的提供方 %s 仍出现在扩展点列表", id)
					}
				}
				return nil
			})
			return nil
		}})
	}
	startTestPlugins(t, plugins...)
	providers, err := host.Providers(extensionService)
	if err != nil || len(providers) != 2 || providers[0].PluginID != "first" || providers[1].PluginID != "second" {
		t.Fatalf("应按插件 ID 返回两个提供方，实际为 %v，错误 %v", providers, err)
	}
	for _, provider := range providers {
		resp, err := testv1.NewProbeExtensionServiceClient(provider.Conn).Inspect(t.Context(), &testv1.InspectRequest{})
		if err != nil || resp.GetProviderId() != provider.PluginID || resp.GetCallerId() != "caller" {
			t.Errorf("分别调用 %s，得到 %v，错误 %v", provider.PluginID, resp, err)
		}
	}
	_, err = testv1.NewProbeServiceClient(providers[0].Conn).Tunnel(t.Context())
	assertRPCError(t, err, "SERVICE_CONNECTION_MISMATCH", codes.PermissionDenied, http.StatusForbidden, probeService)
}

func TestServiceErrors(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	var rpc testv1.ProbeServiceClient
	caller := probeCaller(&rpc)
	if err := plugintest.Start(t, plugintest.Options{Logger: logger}, probeProvider(), caller); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"panic", "unexpected"} {
		_, err := rpc.Exchange(t.Context(), &testv1.ExchangeRequest{Action: action})
		app := assertRPCError(t, err, "INTERNAL_ERROR", codes.Internal, http.StatusInternalServerError, "内部错误")
		if app.Message != "内部错误" {
			t.Errorf("客户端收到了内部细节：%q", app.Message)
		}
	}
	_, err := rpc.Exchange(t.Context(), &testv1.ExchangeRequest{Action: "invalid"})
	app := assertRPCError(t, err, invalidProbe.Code, invalidProbe.GRPCCode, invalidProbe.HTTPStatus, invalidProbe.Message)
	if app != *invalidProbe {
		t.Errorf("业务错误应完整还原，得到 %+v，期望 %+v", app, invalidProbe)
	}
	for _, action := range []string{"panic", "invalid"} {
		stream, err := rpc.Tunnel(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&testv1.TunnelRequest{Action: action}); err != nil {
			t.Fatal(err)
		}
		_, err = stream.Recv()
		if action == "panic" {
			assertRPCError(t, err, "INTERNAL_ERROR", codes.Internal, http.StatusInternalServerError, "内部错误")
		} else {
			assertRPCError(t, err, invalidProbe.Code, invalidProbe.GRPCCode, invalidProbe.HTTPStatus, invalidProbe.Message)
		}
	}
	if _, err := rpc.Exchange(t.Context(), &testv1.ExchangeRequest{}); err != nil {
		t.Fatalf("处理函数 panic 后仍应提供服务：%v", err)
	}
	out := logs.String()
	requestID := regexp.MustCompile(`request_id=[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`)
	for _, fragment := range []string{"plugin_id=provider", "caller_id=caller", "测试 panic 细节", "测试流式 panic 细节", "测试内部错误细节", "grpc_code=Internal"} {
		if !strings.Contains(out, fragment) {
			t.Errorf("RPC 日志缺少 %q", fragment)
		}
	}
	if !requestID.MatchString(out) {
		t.Error("RPC 日志缺少 UUIDv7 请求 ID")
	}
}

func TestServiceStreamCanceledOnUnload(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var stream grpc.BidiStreamingClient[testv1.TunnelRequest, testv1.TunnelResponse]
	if !t.Run("启动内核并建立流", func(t *testing.T) {
		client := startProbeClient(t, probeProvider())
		var err error
		stream, err = client.Tunnel(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&testv1.TunnelRequest{}); err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Recv(); err != nil {
			t.Fatal(err)
		}
	}) {
		return
	}
	if _, err := stream.Recv(); status.Code(err) != codes.Canceled {
		t.Errorf("卸载插件后流应取消，错误 %v", err)
	}
}

type blockingProbe struct {
	testv1.UnimplementedProbeServiceServer
	entered, exited chan struct{}
}

func (p blockingProbe) Exchange(ctx context.Context, _ *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	close(p.entered)
	<-ctx.Done()
	close(p.exited)
	return nil, ctx.Err()
}

func TestServiceHandlerExitsBeforeCleanup(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	handler := blockingProbe{entered: make(chan struct{}), exited: make(chan struct{})}
	done := make(chan error, 1)
	if !t.Run("在处理请求时卸载", func(t *testing.T) {
		provider := testPlugin{id: "provider", provides: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeServiceServer(host, handler)
			host.Defer(func() error {
				select {
				case <-handler.exited:
					return nil
				default:
					return errors.New("处理函数仍在运行时开始清理插件资源")
				}
			})
			return nil
		}}
		client := startProbeClient(t, provider)
		go func() {
			_, err := client.Exchange(ctx, &testv1.ExchangeRequest{})
			done <- err
		}()
		select {
		case <-handler.entered:
		case <-ctx.Done():
			t.Fatal("处理函数未开始运行")
		}
	}) {
		return
	}
	if err := <-done; status.Code(err) != codes.Canceled {
		t.Errorf("插件卸载应取消正在处理的请求，错误 %v", err)
	}
}

func probeProvider() testPlugin {
	return testPlugin{id: "provider", provides: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		testv1.RegisterProbeServiceServer(host, probe{})
		return nil
	}}
}

func probeCaller(client *testv1.ProbeServiceClient) testPlugin {
	return testPlugin{id: "caller", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(probeService)
		if err != nil {
			return err
		}
		*client = testv1.NewProbeServiceClient(conn)
		return nil
	}}
}

func startProbeClient(t *testing.T, plugins ...sdk.Plugin) testv1.ProbeServiceClient {
	t.Helper()
	var client testv1.ProbeServiceClient
	startTestPlugins(t, append(plugins, probeCaller(&client))...)
	return client
}

func startTestPlugins(t *testing.T, plugins ...sdk.Plugin) {
	t.Helper()
	if err := plugintest.Start(t, plugintest.Options{}, plugins...); err != nil {
		t.Fatal(err)
	}
}

func closeTunnel(t *testing.T, stream grpc.BidiStreamingClient[testv1.TunnelRequest, testv1.TunnelResponse]) {
	t.Helper()
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("正常结束的流应返回 EOF，实际为 %v", err)
	}
}

func checkSizeResult(t *testing.T, size, payloadAtLimit int, err error, direction string) {
	t.Helper()
	if size == payloadAtLimit {
		if err != nil {
			t.Fatalf("正好 4 MiB 的%s应成功，错误 %v", direction, err)
		}
		return
	}
	assertRPCError(t, err, "SERVICE_MESSAGE_TOO_LARGE", codes.ResourceExhausted, http.StatusRequestEntityTooLarge, direction+"消息为 4194305 字节，超过 4 MiB")
}

func assertRPCError(t *testing.T, err error, code string, grpcCode codes.Code, httpStatus int, message string) errs.Error {
	t.Helper()
	app, ok := errs.FromGRPC(err)
	if !ok || app.Code != code || app.GRPCCode != grpcCode || app.HTTPStatus != httpStatus || !strings.Contains(app.Message, message) {
		t.Fatalf("应收到 %s、gRPC %s、HTTP %d 和文案 %q，实际错误 %v", code, grpcCode, httpStatus, message, err)
	}
	st := status.Convert(err)
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() == code && st.Code() == grpcCode {
			return *app
		}
	}
	t.Fatalf("gRPC 状态缺少业务错误码 %q：%v", code, st)
	return errs.Error{}
}

func TestExtensionProviderCanCallItself(t *testing.T) {
	var host sdk.Host
	startTestPlugins(t, testPlugin{id: "self", provides: []string{extensionService}, dependencies: []string{extensionService}, start: func(_ context.Context, h sdk.Host) error {
		host = h
		testv1.RegisterProbeExtensionServiceServer(h, extension{id: "self"})
		return nil
	}})
	providers, err := host.Providers(extensionService)
	if err != nil || len(providers) != 1 || providers[0].PluginID != "self" {
		t.Fatalf("启动后应发现自身：%v，%v", providers, err)
	}
	resp, err := testv1.NewProbeExtensionServiceClient(providers[0].Conn).Inspect(t.Context(), &testv1.InspectRequest{})
	if err != nil || resp.GetProviderId() != "self" || resp.GetCallerId() != "self" {
		t.Fatalf("调用自身扩展点：%v，%v", resp, err)
	}
}
