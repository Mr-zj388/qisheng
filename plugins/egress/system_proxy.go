package egress

import (
	"context"
	"net/url"
	"os"
	"strings"
)

// systemProxySource 按目的地解析系统路由。nil 代理表示直连。
type systemProxySource interface {
	resolve(context.Context, *url.URL) (*url.URL, error)
}

type environmentProxy struct{}

func (environmentProxy) resolve(_ context.Context, target *url.URL) (*url.URL, error) {
	if bypassesProxy(proxyEnv("NO_PROXY"), target) {
		return nil, nil
	}
	name := "HTTP_PROXY"
	if target.Scheme == "https" {
		name = "HTTPS_PROXY"
	}
	raw := proxyEnv(name)
	if raw == "" {
		raw = proxyEnv("ALL_PROXY")
	}
	if raw == "" {
		return nil, nil
	}
	// 兼容 HTTP_PROXY=host:port 的常见写法。
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	proxy, err := parseProxy(raw, false)
	if err != nil {
		return nil, errInvalidEnvironmentProxy
	}
	return proxy, nil
}

func proxyEnv(name string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		value = strings.TrimSpace(os.Getenv(strings.ToLower(name)))
	}
	return value
}
