package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk"
	sdkegress "github.com/Mr-zj388/qisheng/sdk/egress"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

type egressConsumer struct {
	host   sdk.Host
	route  egressv1.EgressServiceClient
	client *http.Client
	server *egressTestServer
}

type egressTestServer struct{ host sdk.Host }

func (*egressTestServer) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "server", Version: "0.0.0",
		Permissions:  &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
	}
}

func (s *egressTestServer) Start(_ context.Context, host sdk.Host) error {
	s.host = host
	return nil
}

func (s *egressTestServer) userContext(ctx context.Context) context.Context {
	return s.host.WithRequester(ctx, &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
}

func (*egressConsumer) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "networkprobe", Version: "0.0.0",
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: egressv1.EgressService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
	}
}

func (p *egressConsumer) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	client, err := sdkegress.NewClient(host)
	if err != nil {
		return err
	}
	conn, err := host.Dependency(egressv1.EgressService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.route, p.client = egressv1.NewEgressServiceClient(conn), client
	return nil
}

func startEgress(t *testing.T) *egressConsumer {
	t.Helper()
	return startEgressWith(t, egress.New("0.0.0"))
}

func startEgressWith(t *testing.T, network sdk.Plugin) *egressConsumer {
	t.Helper()
	return startEgressWithLogger(t, network, nil)
}

func startEgressWithLogger(t *testing.T, network sdk.Plugin, logger *slog.Logger) *egressConsumer {
	t.Helper()
	consumer := &egressConsumer{server: &egressTestServer{}}
	if err := plugintest.Start(t, plugintest.Options{Logger: logger, CriticalPluginIDs: []string{"networkprobe", "server"}},
		storage.New("0.0.0", t.TempDir()), secrets.New("0.0.0"), network, consumer, consumer.server,
	); err != nil {
		t.Fatal(err)
	}
	return consumer
}

func (p *egressConsumer) save(t *testing.T, mode, address, exceptions, credentials string) {
	t.Helper()
	h := egressSettingsHandler(t, p.server.host)
	body := fmt.Sprintf(`{"mode":%q,"proxyAddress":%q,"exceptions":%q%s}`, mode, address, exceptions, credentials)
	req := httptest.NewRequestWithContext(p.server.userContext(t.Context()), http.MethodPut, "/api/egress/settings", strings.NewReader(body))
	writer := httptest.NewRecorder()
	h.ServeHTTP(writer, req)
	if writer.Code != http.StatusOK {
		t.Fatalf("保存网络设置返回 HTTP %d：%s", writer.Code, writer.Body)
	}
}

func egressSettingsHandler(t *testing.T, host sdk.Host) http.Handler {
	t.Helper()
	providers, err := host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 || providers[0].PluginID != "egress" {
		t.Fatalf("取得出网 HTTP 隧道：%v，%v", providers, err)
	}
	return httpx.RouteHandler(serverv1.NewRouteProviderClient(providers[0].Conn), slog.New(slog.DiscardHandler))
}

func TestEgressSettingsRejectOtherPlugin(t *testing.T) {
	p := startEgress(t)
	for _, caller := range []struct {
		name string
		host sdk.Host
		ctx  context.Context
	}{
		{"其他插件转发用户请求", p.host, p.server.userContext(t.Context())},
		{"server 发出的系统请求", p.server.host, t.Context()},
	} {
		h := egressSettingsHandler(t, caller.host)
		for _, tc := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/egress/settings", ""},
			{http.MethodPut, "/api/egress/settings", `{"mode":"PROXY_MODE_DIRECT"}`},
			{http.MethodPost, "/api/egress/settings/test", `{"url":"http://127.0.0.1:1/"}`},
		} {
			request := httptest.NewRequestWithContext(caller.ctx, tc.method, tc.path, strings.NewReader(tc.body))
			response := httptest.NewRecorder()
			h.ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized {
				t.Errorf("%s %s %s 得到 HTTP %d，期望 401", caller.name, tc.method, tc.path, response.Code)
			}
		}
	}
}

func TestEgressExceptionRouting(t *testing.T) {
	p := startEgress(t)
	const proxy = "http://127.0.0.1:12345"
	p.save(t, "PROXY_MODE_MANUAL", proxy,
		"example.com, .example.net, *.example.org\nport.test:443 [2001:db8::1]:8080 10.0.0.0/8", "")
	for _, tc := range []struct {
		target string
		direct bool
	}{
		{"https://example.com", true},
		{"https://API.Example.COM./", true},
		{"https://notexample.com", false},
		{"https://example.com.other", false},
		{"https://example.net", true},
		{"https://www.example.net", true},
		{"https://example.org", true},
		{"https://api.example.org", true},
		{"https://port.test", true},
		{"https://port.test:443", true},
		{"https://port.test:0443", true},
		{"http://port.test", false},
		{"http://api.port.test:443", true},
		{"http://[2001:db8::1]:8080", true},
		{"http://[2001:db8::1]", false},
		{"http://10.12.34.56", false},
		{"http://localhost", true},
		{"http://sub.LocalHost.", true},
		{"http://127.42.5.6:8080", true},
		{"http://[::1]", true},
		{"http://[::ffff:127.0.0.9]", true},
		{"http://[::ffff:7f00:1]", true},
		{"http://[::ffff:c000:201]", false},
		{"http://[::]", true},
		{"http://0.0.0.0", true},
	} {
		t.Run(tc.target, func(t *testing.T) {
			want := proxy
			if tc.direct {
				want = ""
			}
			assertEgressRoute(t, p.route, tc.target, want)
		})
	}
	p.save(t, "PROXY_MODE_MANUAL", proxy, "ignore.test, *", "")
	assertEgressRoute(t, p.route, "https://arbitrary.test", "")
}

func TestEgressSystemEnvironment(t *testing.T) {
	p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{
		ReadConfig: func() (egress.SystemProxyConfig, error) { return egress.SystemProxyConfig{}, nil },
	}))
	t.Setenv("HTTP_PROXY", "http://http-proxy.test:8080")
	t.Setenv("HTTPS_PROXY", "https://https-proxy.test:8443")
	t.Setenv("ALL_PROXY", "socks5://fallback.test:1080")
	t.Setenv("NO_PROXY", ".env-bypass.test:443")
	// 新数据目录默认跟随系统。
	assertEgressRoute(t, p.route, "http://example.test", "http://http-proxy.test:8080")
	assertEgressRoute(t, p.route, "https://example.test", "https://https-proxy.test:8443")
	assertEgressRoute(t, p.route, "https://sub.env-bypass.test", "")
	assertEgressRoute(t, p.route, "http://sub.env-bypass.test", "http://http-proxy.test:8080")
	assertEgressRoute(t, p.route, "https://localhost", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	assertEgressRoute(t, p.route, "http://example.test", "socks5://fallback.test:1080")
	assertEgressRoute(t, p.route, "https://example.test", "socks5://fallback.test:1080")
	t.Setenv("ALL_PROXY", "")
	assertEgressRoute(t, p.route, "https://example.test", "")
	t.Setenv("HTTP_PROXY", "http://http-proxy.test:8080")
	p.save(t, "PROXY_MODE_DIRECT", "", "", "")
	assertEgressRoute(t, p.route, "http://example.test", "")
	p.save(t, "PROXY_MODE_SYSTEM", "", "example.test", "")
	assertEgressRoute(t, p.route, "http://example.test", "")
	assertEgressRoute(t, p.route, "http://another.test", "http://http-proxy.test:8080")
	t.Setenv("HTTP_PROXY", "ftp://user:sensitive-value@localhost:21")
	route, err := p.route.ResolveRoute(t.Context(), &egressv1.ResolveRouteRequest{Url: "http://another.test"})
	if err == nil || route.GetProxyUrl() != "" || strings.Contains(err.Error(), "sensitive-value") {
		t.Fatalf("无法使用的环境代理应返回无凭据的错误")
	}
}

func assertEgressRoute(t *testing.T, client egressv1.EgressServiceClient, target, expected string) {
	t.Helper()
	actual, err := client.ResolveRoute(t.Context(), &egressv1.ResolveRouteRequest{Url: target})
	if err != nil || actual.GetProxyUrl() != expected {
		t.Fatalf("解析 %s 得到代理 %q，期望 %q：%v", target, actual.GetProxyUrl(), expected, err)
	}
}

func TestEgressClientKeepsStreamsWhileSwitchingRoutes(t *testing.T) {
	p := startEgress(t)
	direct := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "直连")
	}))
	defer direct.Close()
	streamDone := make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() || r.URL.Host != "origin.test" || r.Header.Get("Proxy-Authorization") != "Basic dTpw" {
			http.Error(w, "未使用 HTTP 代理请求及凭据", http.StatusForbidden)
			return
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, direct.URL, http.StatusFound)
			return
		}
		if r.URL.Path != "/stream" {
			_, _ = io.WriteString(w, "HTTP 代理")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: 开始\n\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-streamDone:
			_, _ = io.WriteString(w, "data: 结束\n\n")
		case <-r.Context().Done():
		}
	}))
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	alternate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.IsAbs() || r.URL.Host != "origin.test" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "新 HTTP 代理")
	}))
	defer alternate.Close()
	p.save(t, "PROXY_MODE_MANUAL", proxy.URL, "", `,"proxyUsername":"u","proxyPassword":"p"`)
	assertEgressBody(t, ctx, p.client, "http://origin.test/", "HTTP 代理")
	assertEgressBody(t, ctx, p.client, direct.URL, "直连")
	assertEgressBody(t, ctx, p.client, "http://origin.test/redirect", "直连")

	response := requestEgress(t, ctx, p.client, "http://origin.test/stream")
	defer func() { _ = response.Body.Close() }()
	reader := bufio.NewReader(response.Body)
	if line, err := reader.ReadString('\n'); err != nil || line != "data: 开始\n" {
		t.Fatalf("首条流式消息：%q，%v", line, err)
	}
	p.save(t, "PROXY_MODE_MANUAL", alternate.URL, "", "")
	assertEgressBody(t, ctx, p.client, "http://origin.test/", "新 HTTP 代理")
	close(streamDone)
	if remaining, err := io.ReadAll(reader); err != nil || string(remaining) != "\ndata: 结束\n\n" {
		t.Fatalf("更改设置后原流的剩余响应：%q，%v", remaining, err)
	}
	p.save(t, "PROXY_MODE_MANUAL", proxy.URL, "", `,"proxyUsername":"u"`)
	assertEgressBody(t, ctx, p.client, "http://origin.test/", "HTTP 代理")
	p.save(t, "PROXY_MODE_DIRECT", proxy.URL, "", "")
	assertEgressRoute(t, p.route, "http://origin.test/", "")
}

func TestEgressClientUsesSOCKS5(t *testing.T) {
	p := startEgress(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	result := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			result <- err
			return
		}
		defer func() { _ = conn.Close() }()
		result <- serveSOCKS5Probe(conn)
	}()
	p.save(t, "PROXY_MODE_MANUAL", "socks5://"+listener.Addr().String(), "", `,"proxyUsername":"a","proxyPassword":"b"`)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	assertEgressBody(t, ctx, p.client, "http://socks-origin.test:8080/", "SOCKS5")
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func serveSOCKS5Probe(conn net.Conn) error {
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	// SOCKS5 协商、用户名密码认证、以域名发起 CONNECT。
	exchanges := []struct{ request, reply string }{
		{"\x05\x02\x00\x02", "\x05\x02"},
		{"\x01\x01a\x01b", "\x01\x00"},
		{"\x05\x01\x00\x03\x11socks-origin.test\x1f\x90", "\x05\x00\x00\x01\x7f\x00\x00\x01\x00\x00"},
	}
	for _, exchange := range exchanges {
		request := make([]byte, len(exchange.request))
		if _, err := io.ReadFull(reader, request); err != nil {
			return err
		}
		if string(request) != exchange.request {
			return fmt.Errorf("收到意外的 SOCKS5 报文：%x", request)
		}
		if _, err := io.WriteString(conn, exchange.reply); err != nil {
			return err
		}
	}
	request, err := http.ReadRequest(reader)
	if err != nil {
		return err
	}
	defer func() { _ = request.Body.Close() }()
	if request.Host != "socks-origin.test:8080" || request.URL.IsAbs() {
		return fmt.Errorf("SOCKS5 隧道中的目标错误：%s %s", request.Host, request.URL)
	}
	_, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\nConnection: close\r\n\r\nSOCKS5")
	return err
}

func requestEgress(t *testing.T, ctx context.Context, client *http.Client, target string) *http.Response {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		t.Fatalf("请求 %s 返回 HTTP %d", target, response.StatusCode)
	}
	return response
}

func assertEgressBody(t *testing.T, ctx context.Context, client *http.Client, target, expected string) {
	t.Helper()
	response := requestEgress(t, ctx, client, target)
	defer func() { _ = response.Body.Close() }()
	if body, err := io.ReadAll(response.Body); err != nil || string(body) != expected {
		t.Fatalf("请求 %s 得到 %q，期望 %q：%v", target, body, expected, err)
	}
}
