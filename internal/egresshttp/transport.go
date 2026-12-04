// Package egresshttp 提供 SDK 与出网插件诊断共用的 HTTP 传输。
package egresshttp

import (
	"net"
	"net/http"
	"time"
)

// NewTransport 保留 Windows 的系统证书验证和标准库的按路由复用。
// Proxy 由调用方设置。空闲连接回收不限制请求或响应流的持续时间。
func NewTransport() *http.Transport {
	return &http.Transport{
		DialContext:       (&net.Dialer{KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2: true,
		MaxIdleConns:      100,
		IdleConnTimeout:   90 * time.Second,
	}
}
