package kernel_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	testv1 "github.com/Mr-zj388/qisheng/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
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
