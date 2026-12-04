package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	"github.com/Mr-zj388/qisheng/internal/egresshttp"
	"github.com/Mr-zj388/qisheng/sdk"
	"google.golang.org/grpc"
)

type routeTestHost struct {
	sdk.Host
	t *testing.T
	grpc.ClientConnInterface
}

func (h routeTestHost) Dependency(string) (grpc.ClientConnInterface, error) {
	return h.ClientConnInterface, nil
}

func (h routeTestHost) Defer(cleanup func() error) {
	h.t.Cleanup(func() {
		if err := cleanup(); err != nil {
			h.t.Error(err)
		}
	})
}

type selectedProxy struct {
	grpc.ClientConnInterface
	address string
}

func (p *selectedProxy) Invoke(_ context.Context, method string, _, reply any, _ ...grpc.CallOption) error {
	if method != egressv1.EgressService_ResolveRoute_FullMethodName {
		return fmt.Errorf("收到意外的 RPC：%s", method)
	}
	reply.(*egressv1.ResolveRouteResponse).ProxyUrl = p.address
	return nil
}

func TestClientSwitchesRouteWithActiveHTTP2Stream(t *testing.T) {
	finish := make(chan struct{})
	originalClosed := make(chan struct{}, 1)
	original := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			_, _ = io.WriteString(w, "旧路由开始\n")
			if err := http.NewResponseController(w).Flush(); err != nil {
				return
			}
			select {
			case <-finish:
				_, _ = io.WriteString(w, "旧路由结束\n")
			case <-r.Context().Done():
			}
			return
		}
		_, _ = io.WriteString(w, "旧路由")
	}))
	original.EnableHTTP2 = true
	original.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case originalClosed <- struct{}{}:
			default:
			}
		}
	}
	original.StartTLS()
	defer original.Close()
	alternate := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "新路由")
	}))
	alternate.EnableHTTP2 = true
	alternate.StartTLS()
	defer alternate.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != strings.TrimPrefix(original.URL, "https://") {
			t.Errorf("收到意外的代理请求：%s %s", r.Method, r.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		tunnelTo(w, strings.TrimPrefix(alternate.URL, "https://"))
	}))
	defer proxy.Close()

	roots := x509.NewCertPool()
	roots.AddCert(original.Certificate())
	roots.AddCert(alternate.Certificate())
	routes := &selectedProxy{}
	host := routeTestHost{t: t, ClientConnInterface: routes}
	client, err := newClient(host, func(proxy *url.URL) *egresshttp.Transport {
		transport := egresshttp.NewTransport(proxy)
		transport.TLSClientConfig = &tls.Config{RootCAs: roots}
		return transport
	})
	if err != nil {
		t.Fatal(err)
	}
	client.Transport.(*routePool).idleTimeout = 100 * time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	stream := requestHTTP2(t, ctx, client, original.URL+"/stream")
	defer func() { _ = stream.Close() }()
	reader := bufio.NewReader(stream)
	if first, err := reader.ReadString('\n'); err != nil || first != "旧路由开始\n" {
		t.Fatalf("收到旧路由流的首行 %q：%v", first, err)
	}

	routes.address = proxy.URL
	body := requestHTTP2(t, ctx, client, original.URL)
	defer func() { _ = body.Close() }()
	if data, err := io.ReadAll(body); err != nil || string(data) != "新路由" {
		t.Fatalf("切换后同一 HTTPS 目标返回 %q，期望走新路由：%v", data, err)
	}
	close(finish)
	if data, err := io.ReadAll(reader); err != nil || string(data) != "旧路由结束\n" {
		t.Fatalf("切换后的原流剩余数据 %q：%v", data, err)
	}
	select {
	case <-originalClosed:
	case <-ctx.Done():
		t.Fatal("旧路由流结束后空闲的 HTTP/2 连接没有被回收")
	}
}

func requestHTTP2(t *testing.T, ctx context.Context, client *http.Client, target string) io.ReadCloser {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if response.ProtoMajor != 2 || response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		t.Fatalf("期望 HTTP/2 200，得到 %s %s", response.Proto, response.Status)
	}
	return response.Body
}

func tunnelTo(w http.ResponseWriter, address string) {
	upstream, err := net.DialTimeout("tcp", address, 3*time.Second)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = client.Close() }()
	if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err := buffered.Flush(); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, buffered)
		_ = upstream.Close()
	}()
	_, _ = io.Copy(client, upstream)
	_ = client.Close()
	<-done
}
