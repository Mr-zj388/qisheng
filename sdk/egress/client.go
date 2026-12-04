// Package egress 提供插件发起出网 HTTP 请求的入口。
package egress

import (
	"fmt"
	"net/http"
	"net/url"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	"github.com/Mr-zj388/qisheng/internal/egresshttp"
	"github.com/Mr-zj388/qisheng/sdk"
)

// ErrProxyUnavailable 表示无法连接到出网策略指定的代理。
var ErrProxyUnavailable = egresshttp.ErrProxyUnavailable

// ErrProxyAuthRequired 表示代理建立隧道时要求认证。
var ErrProxyAuthRequired = egresshttp.ErrProxyAuthRequired

// NewClient 需要清单声明 egress.v1.EgressService，客户端随插件实例关闭空闲连接。
// 每次请求重新解析路由，建连最多 30 秒。请求和响应流的额外时限由调用方通过上下文设置。
func NewClient(host sdk.Host) (*http.Client, error) {
	return newClient(host, egresshttp.NewTransport)
}

func newClient(host sdk.Host, newTransport func(*url.URL) *egresshttp.Transport) (*http.Client, error) {
	conn, err := host.Dependency(egressv1.EgressService_ServiceDesc.ServiceName)
	if err != nil {
		return nil, fmt.Errorf("取得出网服务: %w", err)
	}
	transport := &routePool{
		resolver:     egressv1.NewEgressServiceClient(conn),
		newTransport: newTransport,
		idleTimeout:  egresshttp.IdleConnTimeout,
		routes:       make(map[string]*pooledRoute),
	}
	host.Defer(func() error {
		transport.CloseIdleConnections()
		return nil
	})
	return &http.Client{Transport: transport}, nil
}

func (p *routePool) resolve(req *http.Request) (string, error) {
	// 目的 URL 可能携带调用方的认证信息，解析路由只需其余 URL 字段。
	target := *req.URL
	target.User = nil
	route, err := p.resolver.ResolveRoute(req.Context(), &egressv1.ResolveRouteRequest{Url: target.String()})
	if err != nil {
		return "", fmt.Errorf("解析出网路由: %w", err)
	}
	return route.GetProxyUrl(), nil
}
