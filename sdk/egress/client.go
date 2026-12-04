// Package egress 提供插件发起出网 HTTP 请求的入口。
package egress

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	"github.com/Mr-zj388/qisheng/internal/egresshttp"
	"github.com/Mr-zj388/qisheng/sdk"
)

// NewClient 需要清单声明 egress.v1.EgressService，客户端随插件实例关闭空闲连接。
// 每次请求重新解析路由。调用方用请求上下文或传输设置控制超时。
func NewClient(host sdk.Host) (*http.Client, error) {
	conn, err := host.Dependency(egressv1.EgressService_ServiceDesc.ServiceName)
	if err != nil {
		return nil, fmt.Errorf("取得出网服务: %w", err)
	}
	routes := egressv1.NewEgressServiceClient(conn)
	transport := egresshttp.NewTransport()
	transport.Proxy = func(req *http.Request) (*url.URL, error) {
		// 目的 URL 可能携带调用方的认证信息，解析路由只需其余 URL 字段。
		target := *req.URL
		target.User = nil
		route, err := routes.ResolveRoute(req.Context(), &egressv1.ResolveRouteRequest{Url: target.String()})
		if err != nil {
			return nil, fmt.Errorf("解析出网路由: %w", err)
		}
		if route.GetProxyUrl() == "" {
			return nil, nil
		}
		proxy, err := url.Parse(route.GetProxyUrl())
		if err != nil {
			return nil, errors.New("出网服务返回的代理地址无法解析")
		}
		return proxy, nil
	}
	host.Defer(func() error {
		transport.CloseIdleConnections()
		return nil
	})
	return &http.Client{Transport: transport}, nil
}
