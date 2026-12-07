package kernel_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

func TestRequesterTransmittedThroughPluginCalls(t *testing.T) {
	host, client := startRequesterChain(t, plugintest.Options{}, func(_ sdk.Host, ctx context.Context) context.Context {
		// 修改读到的值不能改变后续调用的身份。
		sdk.Requester(ctx).Kind = commonv1.RequesterKind_REQUESTER_KIND_SYSTEM
		return ctx
	})
	for _, want := range []*commonv1.Requester{
		{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER},
		{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP},
		{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_CLI},
		{Kind: commonv1.RequesterKind_REQUESTER_KIND_ACCESS_TOKEN, Client: commonv1.ClientKind_CLIENT_KIND_MCP, AccessTokenId: "token-id"},
	} {
		input := proto.CloneOf(want)
		ctx := host.WithRequester(t.Context(), input)
		input.Client = commonv1.ClientKind_CLIENT_KIND_UNSPECIFIED
		response, err := client.Exchange(ctx, &testv1.ExchangeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, response.GetRequester(), want)
		assertRequester(t, response.GetForwardedRequester(), want)
		if response.GetCallerId() != "entry" || response.GetForwardedCallerId() != "relay" {
			t.Fatalf("调用方应逐跳重新标记，实际为 %v", response)
		}
	}

	want := &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP,
	}
	ctx := host.WithRequester(t.Context(), want)
	stream, err := client.Tunnel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&testv1.TunnelRequest{}); err != nil {
		t.Fatal(err)
	}
	response, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	assertRequester(t, response.GetRequester(), want)
	closeTunnel(t, stream)
}

func TestRequesterPermissionDenied(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	host, client := startRequesterChain(t, plugintest.Options{Logger: logger}, func(host sdk.Host, ctx context.Context) context.Context {
		return host.WithRequester(ctx, &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_MCP,
		})
	})
	system := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}
	user := &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	}
	for _, tc := range []struct {
		ctx  context.Context
		want *commonv1.Requester
	}{
		{ctx: t.Context(), want: system},
		{ctx: host.WithRequester(t.Context(), user), want: user},
	} {
		response, err := client.Exchange(tc.ctx, &testv1.ExchangeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, response.GetRequester(), tc.want)
		assertRequester(t, response.GetForwardedRequester(), tc.want)
	}
	warnings := 0
	for line := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "plugin_id=relay") &&
			strings.Contains(line, "插件未声明设定请求者权限") {
			warnings++
		}
	}
	if warnings != 2 {
		t.Fatalf("应记录 relay 的两次无权限设定，实际记录了 %d 次", warnings)
	}
}

func TestRequesterFromManagedGoroutine(t *testing.T) {
	var client testv1.ProbeServiceClient
	trigger := make(chan struct{})
	type result struct {
		response *testv1.ExchangeResponse
		err      error
	}
	results := make(chan result, 1)
	var host sdk.Host
	caller := probeCaller(&client)
	start := caller.start
	caller.setRequester = true
	caller.start = func(ctx context.Context, h sdk.Host) error {
		if err := start(ctx, h); err != nil {
			return err
		}
		host = h
		h.Go(func(ctx context.Context) error {
			select {
			case <-ctx.Done():
				return nil
			case <-trigger:
			}
			response, err := client.Exchange(ctx, &testv1.ExchangeRequest{})
			results <- result{response, err}
			return nil
		})
		return nil
	}
	startTestPlugins(t, probeProvider(), caller)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	user := &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP,
	}
	response, err := client.Exchange(host.WithRequester(ctx, user), &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	assertRequester(t, response.GetRequester(), user)
	close(trigger)
	select {
	case got := <-results:
		if got.err != nil {
			t.Fatal(got.err)
		}
		assertRequester(t, got.response.GetRequester(), &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM})
	case <-ctx.Done():
		t.Fatal("受管 goroutine 的调用未返回")
	}
}

func TestRequesterRejectsInvalidValues(t *testing.T) {
	host, client := startRequesterChain(t, plugintest.Options{}, nil)
	user := &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_CLI,
	}
	ctx := host.WithRequester(t.Context(), user)
	for name, invalid := range map[string]*commonv1.Requester{
		"空":        nil,
		"未知类型":     {Kind: 99, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER},
		"未知客户端":    {Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: 99},
		"用户没有客户端":  {Kind: commonv1.RequesterKind_REQUESTER_KIND_USER},
		"用户带令牌 ID": {Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_CLI, AccessTokenId: "token-id"},
		"令牌没有 ID":  {Kind: commonv1.RequesterKind_REQUESTER_KIND_ACCESS_TOKEN, Client: commonv1.ClientKind_CLIENT_KIND_MCP},
		"系统带客户端":   {Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM, Client: commonv1.ClientKind_CLIENT_KIND_CLI},
	} {
		t.Run(name, func(t *testing.T) {
			response, err := client.Exchange(host.WithRequester(ctx, invalid), &testv1.ExchangeRequest{})
			if err != nil {
				t.Fatal(err)
			}
			assertRequester(t, response.GetForwardedRequester(), user)
		})
	}
	system := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}
	response, err := client.Exchange(host.WithRequester(ctx, system), &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	assertRequester(t, response.GetForwardedRequester(), system)
}

func TestRequesterRejectsIdentityFromAnotherKernel(t *testing.T) {
	_, client := startRequesterChain(t, plugintest.Options{}, nil)
	foreignHost, _ := startRequesterChain(t, plugintest.Options{}, nil)
	ctx := foreignHost.WithRequester(t.Context(), &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
	response, err := client.Exchange(ctx, &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	assertRequester(t, response.GetForwardedRequester(), &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM})
}

func startRequesterChain(t *testing.T, options plugintest.Options, forwardContext func(sdk.Host, context.Context) context.Context) (sdk.Host, testv1.ProbeServiceClient) {
	t.Helper()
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
			handler := probe{target: testv1.NewTargetServiceClient(conn)}
			if forwardContext != nil {
				handler.forwardContext = func(ctx context.Context) context.Context { return forwardContext(host, ctx) }
			}
			testv1.RegisterProbeServiceServer(host, handler)
			return nil
		}}
	var host sdk.Host
	var client testv1.ProbeServiceClient
	entry := probeCaller(&client)
	start := entry.start
	entry.id = "entry"
	entry.setRequester = true
	entry.start = func(ctx context.Context, h sdk.Host) error {
		host = h
		return start(ctx, h)
	}
	if err := plugintest.Start(t, options, final, relay, entry); err != nil {
		t.Fatal(err)
	}
	return host, client
}

func assertRequester(t *testing.T, got, want *commonv1.Requester) {
	t.Helper()
	if !proto.Equal(got, want) {
		t.Fatalf("请求者应为 %v，实际为 %v", want, got)
	}
}

type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type inspectProbe struct {
	testv1.UnimplementedProbeServiceServer
	onExchange func(context.Context) (*testv1.ExchangeResponse, error)
	onTunnel   func(grpc.BidiStreamingServer[testv1.TunnelRequest, testv1.TunnelResponse]) error
}

func (p inspectProbe) Exchange(ctx context.Context, _ *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	if p.onExchange != nil {
		return p.onExchange(ctx)
	}
	return &testv1.ExchangeResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx)}, nil
}

func (p inspectProbe) Tunnel(stream grpc.BidiStreamingServer[testv1.TunnelRequest, testv1.TunnelResponse]) error {
	if p.onTunnel != nil {
		return p.onTunnel(stream)
	}
	for {
		if _, err := stream.Recv(); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if err := stream.Send(&testv1.TunnelResponse{
			CallerId: sdk.CallerID(stream.Context()), Requester: sdk.Requester(stream.Context()),
		}); err != nil {
			return err
		}
	}
}

type inspectTarget struct {
	testv1.UnimplementedTargetServiceServer
	onIdentify func(context.Context) (*testv1.IdentifyResponse, error)
}

func (t inspectTarget) Identify(ctx context.Context, _ *testv1.IdentifyRequest) (*testv1.IdentifyResponse, error) {
	if t.onIdentify != nil {
		return t.onIdentify(ctx)
	}
	return &testv1.IdentifyResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx)}, nil
}

func TestIdentityMetadataSpoofingIgnored(t *testing.T) {
	var logs safeBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var client testv1.ProbeServiceClient
	var entryHost sdk.Host

	checkIncoming := func(ctx context.Context) {
		md, _ := metadata.FromIncomingContext(ctx)
		if len(md.Get(sdk.IdentityMetadataPrefix+"extra")) != 0 {
			t.Errorf("保留前缀下的未知键未被内核清除：%v", md)
		}
		if got := md.Get("x-trace-tag"); len(got) != 1 || got[0] != "keep" {
			t.Errorf("普通业务元数据应保留，实际为 %v", got)
		}
	}

	provider := testPlugin{id: "relay", provides: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		testv1.RegisterProbeServiceServer(host, inspectProbe{
			onExchange: func(ctx context.Context) (*testv1.ExchangeResponse, error) {
				checkIncoming(ctx)
				return &testv1.ExchangeResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx)}, nil
			},
			onTunnel: func(stream grpc.BidiStreamingServer[testv1.TunnelRequest, testv1.TunnelResponse]) error {
				checkIncoming(stream.Context())
				if _, err := stream.Recv(); err != nil {
					return err
				}
				return stream.Send(&testv1.TunnelResponse{
					CallerId: sdk.CallerID(stream.Context()), Requester: sdk.Requester(stream.Context()),
				})
			},
		})
		return nil
	}}
	entry := probeCaller(&client)
	start := entry.start
	entry.id = "entry"
	entry.setRequester = true
	entry.start = func(ctx context.Context, h sdk.Host) error {
		entryHost = h
		return start(ctx, h)
	}
	if err := plugintest.Start(t, plugintest.Options{Logger: logger}, provider, entry); err != nil {
		t.Fatal(err)
	}

	fakeUser := &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	}
	fakeRaw, err := proto.Marshal(fakeUser)
	if err != nil {
		t.Fatal(err)
	}
	spoofedCtx := metadata.NewOutgoingContext(t.Context(), metadata.Pairs(
		sdk.IdentityCallerIDKey, "fake-caller",
		sdk.IdentityRequesterKey, string(fakeRaw),
		sdk.IdentityRequesterHandleKey, "forged-handle",
		sdk.IdentityMetadataPrefix+"extra", "spoofed",
		"x-trace-tag", "keep",
	))
	system := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}

	resp, err := client.Exchange(spoofedCtx, &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetCallerId() != "entry" {
		t.Fatalf("一元调用方应由内核覆盖为 entry，实际为 %q", resp.GetCallerId())
	}
	assertRequester(t, resp.GetRequester(), system)

	stream, err := client.Tunnel(spoofedCtx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&testv1.TunnelRequest{}); err != nil {
		t.Fatal(err)
	}
	streamResp, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if streamResp.GetCallerId() != "entry" {
		t.Fatalf("流式调用方应由内核覆盖为 entry，实际为 %q", streamResp.GetCallerId())
	}
	assertRequester(t, streamResp.GetRequester(), system)
	closeTunnel(t, stream)

	if !strings.Contains(logs.String(), "请求者句柄无效、已过期或与插件实例不匹配") {
		t.Fatalf("伪造句柄应记录警告日志，实际日志为：%s", logs.String())
	}

	// 合法请求者附带伪造调用方和未知保留键时，合法请求者保留，伪造键被清除。
	realUser := &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP,
	}
	validCtx := metadata.NewOutgoingContext(entryHost.WithRequester(t.Context(), realUser), metadata.Pairs(
		sdk.IdentityCallerIDKey, "fake-caller",
		sdk.IdentityMetadataPrefix+"extra", "spoofed",
		"x-trace-tag", "keep",
	))
	resp, err = client.Exchange(validCtx, &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetCallerId() != "entry" {
		t.Fatalf("调用方应由内核覆盖为 entry，实际为 %q", resp.GetCallerId())
	}
	assertRequester(t, resp.GetRequester(), realUser)
}

func TestRequesterHandleBoundToPluginInstance(t *testing.T) {
	var logs safeBuffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	var entryAHost sdk.Host
	var entryAClient, entryBClient testv1.ProbeServiceClient
	var entryBTarget testv1.TargetServiceClient
	var capturedRelayCtx context.Context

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
			targetClient := testv1.NewTargetServiceClient(conn)
			testv1.RegisterProbeServiceServer(host, inspectProbe{
				onExchange: func(ctx context.Context) (*testv1.ExchangeResponse, error) {
					if capturedRelayCtx == nil {
						capturedRelayCtx = context.WithoutCancel(ctx)
					}
					res, err := targetClient.Identify(ctx, &testv1.IdentifyRequest{})
					if err != nil {
						return nil, err
					}
					return &testv1.ExchangeResponse{
						CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx),
						ForwardedCallerId: res.GetCallerId(), ForwardedRequester: res.GetRequester(),
					}, nil
				},
			})
			return nil
		}}
	entryA := testPlugin{id: "entrya", dependencies: []string{probeService}, setRequester: true,
		start: func(_ context.Context, host sdk.Host) error {
			conn, err := host.Dependency(probeService)
			if err != nil {
				return err
			}
			entryAHost = host
			entryAClient = testv1.NewProbeServiceClient(conn)
			return nil
		}}
	entryB := testPlugin{id: "entryb", dependencies: []string{probeService, targetService},
		start: func(_ context.Context, host sdk.Host) error {
			probeConn, err := host.Dependency(probeService)
			if err != nil {
				return err
			}
			targetConn, err := host.Dependency(targetService)
			if err != nil {
				return err
			}
			entryBClient = testv1.NewProbeServiceClient(probeConn)
			entryBTarget = testv1.NewTargetServiceClient(targetConn)
			return nil
		}}
	if err := plugintest.Start(t, plugintest.Options{Logger: logger}, final, relay, entryA, entryB); err != nil {
		t.Fatal(err)
	}

	user := &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	}
	system := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}
	ctxA := entryAHost.WithRequester(t.Context(), user)

	// entry-a 使用自己的句柄正常通过。
	resp, err := entryAClient.Exchange(ctxA, &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	assertRequester(t, resp.GetRequester(), user)
	assertRequester(t, resp.GetForwardedRequester(), user)

	// entry-b 复用 entry-a 的句柄应被拒绝并按系统处理。
	resp, err = entryBClient.Exchange(ctxA, &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	assertRequester(t, resp.GetRequester(), system)
	assertRequester(t, resp.GetForwardedRequester(), system)

	// entry-b 复用 relay 曾经收到的句柄也应被拒绝。
	targetResp, err := entryBTarget.Identify(capturedRelayCtx, &testv1.IdentifyRequest{})
	if err != nil {
		t.Fatal(err)
	}
	assertRequester(t, targetResp.GetRequester(), system)

	if !strings.Contains(logs.String(), "plugin_id=entryb") || !strings.Contains(logs.String(), "请求者句柄无效、已过期或与插件实例不匹配") {
		t.Fatalf("跨实例使用句柄应记录警告日志，实际日志为：%s", logs.String())
	}
}

func TestRequesterHandleInvalidAfterInstanceRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs safeBuffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		var mu sync.Mutex
		var attempts int
		var oldRetainedCtx context.Context
		var newTargetClient testv1.TargetServiceClient
		var entryHost sdk.Host
		var entryClient testv1.ProbeServiceClient
		failRelay := make(chan struct{})
		restarted := make(chan struct{})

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
				targetClient := testv1.NewTargetServiceClient(conn)
				mu.Lock()
				attempts++
				attempt := attempts
				if attempt == 2 {
					newTargetClient = targetClient
					close(restarted)
				}
				mu.Unlock()
				if attempt == 1 {
					host.Go(func(ctx context.Context) error {
						select {
						case <-ctx.Done():
							return nil
						case <-failRelay:
							return errors.New("触发 relay 重启")
						}
					})
				}
				testv1.RegisterProbeServiceServer(host, inspectProbe{
					onExchange: func(ctx context.Context) (*testv1.ExchangeResponse, error) {
						retained, _ := host.RetainRequester(ctx, time.Minute)
						mu.Lock()
						oldRetainedCtx = retained
						mu.Unlock()
						res, err := targetClient.Identify(retained, &testv1.IdentifyRequest{})
						if err != nil {
							return nil, err
						}
						return &testv1.ExchangeResponse{
							CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx),
							ForwardedCallerId: res.GetCallerId(), ForwardedRequester: res.GetRequester(),
						}, nil
					},
				})
				return nil
			}}
		entry := testPlugin{id: "entry", optionalDependencies: []string{probeService}, setRequester: true,
			start: func(_ context.Context, host sdk.Host) error {
				conn, err := host.Dependency(probeService)
				if err != nil {
					return err
				}
				entryHost = host
				entryClient = testv1.NewProbeServiceClient(conn)
				return nil
			}}
		if err := plugintest.Start(t, plugintest.Options{Logger: logger}, final, relay, entry); err != nil {
			t.Fatal(err)
		}

		user := &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_CLI,
		}
		resp, err := entryClient.Exchange(entryHost.WithRequester(t.Context(), user), &testv1.ExchangeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, resp.GetForwardedRequester(), user)

		close(failRelay)
		synctest.Wait()
		if !strings.Contains(logs.String(), "插件实例停止，回收已保留的请求者") {
			t.Fatalf("插件实例停止时应回收已保留句柄并记录日志，实际日志为：%s", logs.String())
		}

		time.Sleep(time.Second)
		synctest.Wait()
		<-restarted

		mu.Lock()
		savedCtx := oldRetainedCtx
		client := newTargetClient
		mu.Unlock()
		afterRestart, err := client.Identify(savedCtx, &testv1.IdentifyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, afterRestart.GetRequester(), &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM})
		if !strings.Contains(logs.String(), "请求者句柄无效、已过期或与插件实例不匹配") {
			t.Fatalf("实例重启后复用旧句柄应记录警告日志，实际日志为：%s", logs.String())
		}
	})
}

func TestRequesterHandleExpiresAfterCallAndEntryLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs safeBuffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		var entryHost sdk.Host
		var entryClient testv1.ProbeServiceClient
		var relayTarget testv1.TargetServiceClient
		var mu sync.Mutex
		var savedUnaryCtx, savedStreamCtx context.Context
		var afterCloseSendRequester *commonv1.Requester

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
				relayTarget = testv1.NewTargetServiceClient(conn)
				testv1.RegisterProbeServiceServer(host, inspectProbe{
					onExchange: func(ctx context.Context) (*testv1.ExchangeResponse, error) {
						mu.Lock()
						savedUnaryCtx = context.WithoutCancel(ctx)
						mu.Unlock()
						res, err := relayTarget.Identify(ctx, &testv1.IdentifyRequest{})
						if err != nil {
							return nil, err
						}
						return &testv1.ExchangeResponse{
							CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx),
							ForwardedCallerId: res.GetCallerId(), ForwardedRequester: res.GetRequester(),
						}, nil
					},
					onTunnel: func(stream grpc.BidiStreamingServer[testv1.TunnelRequest, testv1.TunnelResponse]) error {
						for {
							_, err := stream.Recv()
							if errors.Is(err, io.EOF) {
								// CloseSend 后流仍未结束，句柄应仍然有效。
								res, callErr := relayTarget.Identify(stream.Context(), &testv1.IdentifyRequest{})
								if callErr != nil {
									return callErr
								}
								mu.Lock()
								afterCloseSendRequester = res.GetRequester()
								savedStreamCtx = context.WithoutCancel(stream.Context())
								mu.Unlock()
								return stream.Send(&testv1.TunnelResponse{
									CallerId: sdk.CallerID(stream.Context()), Requester: res.GetRequester(),
								})
							}
							if err != nil {
								return err
							}
						}
					},
				})
				return nil
			}}
		entry := probeCaller(&entryClient)
		start := entry.start
		entry.id = "entry"
		entry.setRequester = true
		entry.start = func(ctx context.Context, h sdk.Host) error {
			entryHost = h
			return start(ctx, h)
		}
		if err := plugintest.Start(t, plugintest.Options{Logger: logger}, final, relay, entry); err != nil {
			t.Fatal(err)
		}

		user := &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
		}
		system := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}

		// 1. 一元调用返回后，未显式保留的句柄即失效。
		resp, err := entryClient.Exchange(entryHost.WithRequester(t.Context(), user), &testv1.ExchangeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, resp.GetForwardedRequester(), user)
		afterUnary, err := relayTarget.Identify(savedUnaryCtx, &testv1.IdentifyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, afterUnary.GetRequester(), system)

		// 2. 流式调用在 CloseSend 后仍有效，流结束后失效。
		stream, err := entryClient.Tunnel(entryHost.WithRequester(t.Context(), user))
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&testv1.TunnelRequest{}); err != nil {
			t.Fatal(err)
		}
		if err := stream.CloseSend(); err != nil {
			t.Fatal(err)
		}
		streamResp, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, streamResp.GetRequester(), user)
		assertRequester(t, afterCloseSendRequester, user)
		if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
			t.Fatalf("流应正常结束，实际为 %v", err)
		}
		synctest.Wait()
		afterStream, err := relayTarget.Identify(savedStreamCtx, &testv1.IdentifyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, afterStream.GetRequester(), system)

		// 3. 入口登记在请求上下文取消后即失效。
		reqCtx, cancelReq := context.WithCancel(t.Context())
		authCtx := entryHost.WithRequester(reqCtx, user)
		detached := context.WithoutCancel(authCtx)
		beforeCancel, err := entryClient.Exchange(detached, &testv1.ExchangeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, beforeCancel.GetForwardedRequester(), user)

		cancelReq()
		synctest.Wait()
		afterCancel, err := entryClient.Exchange(detached, &testv1.ExchangeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, afterCancel.GetForwardedRequester(), system)
	})
}

func TestRetainRequesterLifecycleAndDeadlineCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs safeBuffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		var entryHost sdk.Host
		var finalHost sdk.Host
		var entryClient testv1.ProbeServiceClient
		var relayTarget testv1.TargetServiceClient

		var mu sync.Mutex
		var relayRetainedCtx context.Context
		var relayRelease func()
		var finalRetainedCtx context.Context
		var finalRelease func()
		retainTTL := 2 * time.Second

		leaf := testPlugin{id: "leaf", provides: []string{extensionService}, start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeExtensionServiceServer(host, inspectExtension{})
			return nil
		}}
		final := testPlugin{id: "final", provides: []string{targetService}, dependencies: []string{extensionService},
			start: func(_ context.Context, host sdk.Host) error {
				finalHost = host
				testv1.RegisterTargetServiceServer(host, inspectTarget{
					onIdentify: func(ctx context.Context) (*testv1.IdentifyResponse, error) {
						mu.Lock()
						if finalRetainedCtx == nil {
							// 下游尝试申请更长的 10s 期限，应被限制在原任务的 2s 期限内。
							finalRetainedCtx, finalRelease = host.RetainRequester(ctx, 10*time.Second)
						}
						mu.Unlock()
						return &testv1.IdentifyResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx)}, nil
					},
				})
				return nil
			}}
		relay := testPlugin{id: "relay", provides: []string{probeService}, dependencies: []string{targetService},
			start: func(_ context.Context, host sdk.Host) error {
				conn, err := host.Dependency(targetService)
				if err != nil {
					return err
				}
				relayTarget = testv1.NewTargetServiceClient(conn)
				testv1.RegisterProbeServiceServer(host, inspectProbe{
					onExchange: func(ctx context.Context) (*testv1.ExchangeResponse, error) {
						mu.Lock()
						ttl := retainTTL
						mu.Unlock()
						retained, release := host.RetainRequester(ctx, ttl)
						mu.Lock()
						relayRetainedCtx = retained
						relayRelease = release
						mu.Unlock()
						return &testv1.ExchangeResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx)}, nil
					},
				})
				return nil
			}}
		entry := probeCaller(&entryClient)
		start := entry.start
		entry.id = "entry"
		entry.setRequester = true
		entry.start = func(ctx context.Context, h sdk.Host) error {
			entryHost = h
			return start(ctx, h)
		}
		if err := plugintest.Start(t, plugintest.Options{Logger: logger}, leaf, final, relay, entry); err != nil {
			t.Fatal(err)
		}
		providers, err := finalHost.Providers(extensionService)
		if err != nil || len(providers) != 1 {
			t.Fatalf("应取得扩展点提供方，实际为 providers=%v err=%v", providers, err)
		}
		finalExtension := testv1.NewProbeExtensionServiceClient(providers[0].Conn)

		user := &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_ACCESS_TOKEN, Client: commonv1.ClientKind_CLIENT_KIND_MCP, AccessTokenId: "tok-1",
		}
		system := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}

		// 1. 保留后即使入口请求结束，后台任务仍可代表原请求者调用下游；下游再保留不能延长原期限。
		reqCtx, cancelReq := context.WithCancel(t.Context())
		if _, err := entryClient.Exchange(entryHost.WithRequester(reqCtx, user), &testv1.ExchangeRequest{}); err != nil {
			t.Fatal(err)
		}
		cancelReq()
		synctest.Wait()

		res, err := relayTarget.Identify(relayRetainedCtx, &testv1.IdentifyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, res.GetRequester(), user)

		// 1 秒后（原 2s 期限内）两级保留均仍有效。
		time.Sleep(time.Second)
		synctest.Wait()
		extRes, err := finalExtension.Inspect(finalRetainedCtx, &testv1.InspectRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if extRes.GetProviderId() != user.GetAccessTokenId() {
			t.Fatalf("期限内下游保留句柄应有效，实际令牌 ID 为 %q", extRes.GetProviderId())
		}

		// 再过 1.1 秒（超过原 2s 期限，但远小于下游请求的 10s），两级保留均已到期回收。
		time.Sleep(1100 * time.Millisecond)
		synctest.Wait()
		afterExpiry, err := relayTarget.Identify(relayRetainedCtx, &testv1.IdentifyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, afterExpiry.GetRequester(), system)

		extAfterExpiry, err := finalExtension.Inspect(finalRetainedCtx, &testv1.InspectRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if extAfterExpiry.GetProviderId() != "SYSTEM" {
			t.Fatalf("下游再次保留不得延长原任务期限，到期后应回落系统，实际为 %q", extAfterExpiry.GetProviderId())
		}
		finalRelease()
		relayRelease()

		if !strings.Contains(logs.String(), "已保留请求者") || !strings.Contains(logs.String(), "已保留的请求者到期回收") {
			t.Fatalf("保留与到期回收均应记录日志，实际日志为：%s", logs.String())
		}

		// 2. 显式调用 release 立即回收句柄并记录释放日志。
		mu.Lock()
		retainTTL = 5 * time.Second
		mu.Unlock()
		if _, err := entryClient.Exchange(entryHost.WithRequester(t.Context(), user), &testv1.ExchangeRequest{}); err != nil {
			t.Fatal(err)
		}
		beforeRelease, err := relayTarget.Identify(relayRetainedCtx, &testv1.IdentifyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, beforeRelease.GetRequester(), user)

		relayRelease()
		relayRelease()
		afterRelease, err := relayTarget.Identify(relayRetainedCtx, &testv1.IdentifyRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertRequester(t, afterRelease.GetRequester(), system)
		if !strings.Contains(logs.String(), "已释放保留的请求者") {
			t.Fatalf("释放保留句柄应记录日志，实际日志为：%s", logs.String())
		}
	})
}

type inspectExtension struct {
	testv1.UnimplementedProbeExtensionServiceServer
}

func (inspectExtension) Inspect(ctx context.Context, _ *testv1.InspectRequest) (*testv1.InspectResponse, error) {
	req := sdk.Requester(ctx)
	marker := "SYSTEM"
	if req.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
		marker = req.GetAccessTokenId()
	}
	return &testv1.InspectResponse{ProviderId: marker, CallerId: sdk.CallerID(ctx)}, nil
}
