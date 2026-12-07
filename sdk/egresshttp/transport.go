// Package egresshttp 提供 SDK 与出网插件诊断共用的 HTTP 传输。
package egresshttp

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"sync"
	"time"
)

const (
	connectTimeout = 30 * time.Second
	// IdleConnTimeout 同时用于连接和 SDK 路由池的空闲回收。
	IdleConnTimeout = 90 * time.Second
)

// Transport 在连接交给请求前限制建连时长，保留标准 HTTP/2 和 Windows 系统证书验证。
type Transport struct {
	*http.Transport
}

// ErrProxyUnavailable 表示代理的首跳拨号失败。
var ErrProxyUnavailable = errors.New("无法连接出网代理")

// ErrProxyAuthRequired 表示 HTTP(S) 代理拒绝建立未经认证的隧道。
var ErrProxyAuthRequired = errors.New("出网代理要求认证")

// NewTransport 创建固定使用指定代理的传输。nil 代理表示直连。
func NewTransport(proxy *url.URL) *Transport {
	return newTransport(proxy, connectTimeout)
}

func newTransport(proxy *url.URL, timeout time.Duration) *Transport {
	dialer := &net.Dialer{KeepAlive: 30 * time.Second}
	return transportWithDial(proxy, timeout, dialer.DialContext)
}

func transportWithDial(proxy *url.URL, timeout time.Duration, dial func(context.Context, string, string) (net.Conn, error)) *Transport {
	return &Transport{&http.Transport{
		Proxy: http.ProxyURL(proxy),
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
			if response.StatusCode == http.StatusProxyAuthRequired {
				return ErrProxyAuthRequired
			}
			return nil
		},
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			// net/http 为了保留可复用连接，把拨号与原请求的取消分开。
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			deadline, _ := ctx.Deadline()
			conn, err := dial(ctx, network, address)
			if err != nil {
				if proxy != nil {
					return nil, errors.Join(ErrProxyUnavailable, err)
				}
				return nil, err
			}
			if err := conn.SetDeadline(deadline); err != nil {
				_ = conn.Close()
				return nil, err
			}
			return &connectingConn{Conn: conn}, nil
		},
		ForceAttemptHTTP2: true,
		MaxIdleConns:      100,
		IdleConnTimeout:   IdleConnTimeout,
	}}
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		conn := info.Conn
		// HTTPS 代理可以先建立代理 TLS，再在隧道内建立目标 TLS。
		for {
			wrapped, ok := conn.(*tls.Conn)
			if !ok {
				break
			}
			conn = wrapped.NetConn()
		}
		if conn, ok := conn.(*connectingConn); ok {
			conn.established.Do(func() { _ = conn.SetDeadline(time.Time{}) })
		}
	}}
	return t.Transport.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
}

type connectingConn struct {
	net.Conn
	established sync.Once
}
