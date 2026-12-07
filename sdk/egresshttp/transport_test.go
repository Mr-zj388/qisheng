package egresshttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestTransportClassifiesProxyDialFailure(t *testing.T) {
	refused := errors.New("测试拨号失败")
	for _, proxy := range []*url.URL{nil, {Scheme: "http", Host: "proxy.test:8080"}} {
		transport := transportWithDial(proxy, time.Second, func(_ context.Context, _, address string) (net.Conn, error) {
			want := "origin.test:443"
			if proxy != nil {
				want = proxy.Host
			}
			if address != want {
				t.Errorf("拨号地址为 %q，期望 %q", address, want)
			}
			return nil, refused
		})
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://origin.test", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := transport.RoundTrip(request)
		transport.CloseIdleConnections()
		if err == nil {
			_ = response.Body.Close()
			t.Fatal("拨号失败仍成功建立了连接")
		}
		if !errors.Is(err, refused) || errors.Is(err, ErrProxyUnavailable) != (proxy != nil) {
			t.Fatalf("代理 %v 的拨号错误分类不正确：%v", proxy, err)
		}
	}
}

func TestTransportClosesStalledHandshakes(t *testing.T) {
	for _, scheme := range []string{"", "http", "https", "socks5"} {
		name := scheme
		if name == "" {
			name = "直连 TLS"
		}
		t.Run(name, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = listener.Close() }()
			closed := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					closed <- err
					return
				}
				defer func() { _ = conn.Close() }()
				if err := conn.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
					closed <- err
					return
				}
				// 对端收下协商报文但始终沉默。只在客户端关闭连接后返回 EOF。
				_, err = io.Copy(io.Discard, conn)
				closed <- err
			}()

			target := "https://" + listener.Addr().String()
			var proxy *url.URL
			if scheme != "" {
				target = "https://origin.test"
				proxy = &url.URL{Scheme: scheme, Host: listener.Addr().String()}
			}
			const timeout = 300 * time.Millisecond
			transport := newTransport(proxy, timeout)
			defer transport.CloseIdleConnections()
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := transport.RoundTrip(req)
			if err == nil {
				_ = response.Body.Close()
				t.Fatal("对端未应答，建连不应成功")
			}
			var networkErr net.Error
			if !errors.As(err, &networkErr) || !networkErr.Timeout() || ctx.Err() != nil {
				t.Fatalf("期望传输的建连超时，得到 %v（请求上下文：%v）", err, ctx.Err())
			}
			select {
			case err := <-closed:
				if err != nil {
					t.Fatalf("对端未观察到客户端关闭连接：%v", err)
				}
			case <-ctx.Done():
				t.Fatal("建连超时后 TCP 连接仍未关闭")
			}
		})
	}
}

func TestTransportConnectionBudgetEndsBeforeHTTP2ResponseBody(t *testing.T) {
	finish := make(chan struct{})
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			return
		}
		select {
		case <-finish:
			_, _ = io.WriteString(w, "完成")
		case <-r.Context().Done():
		}
	}))
	origin.EnableHTTP2 = true
	origin.StartTLS()
	defer origin.Close()
	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	const timeout = time.Second
	transport := newTransport(nil, timeout)
	transport.TLSClientConfig = &tls.Config{RootCAs: roots}
	defer transport.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.ProtoMajor != 2 {
		t.Fatalf("期望 HTTP/2，得到 %s", response.Proto)
	}
	// 确保流中的下一段出现在建连时限之后。
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-timer.C:
		close(finish)
	case <-ctx.Done():
		t.Fatal("等待跨过建连时限失败")
	}
	if body, err := io.ReadAll(response.Body); err != nil || string(body) != "完成" {
		t.Fatalf("响应流超过建连时限后返回 %q：%v", body, err)
	}
}
