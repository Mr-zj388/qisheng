package egress_test

import (
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/egress"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
)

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
