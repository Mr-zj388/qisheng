package server

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
)

type localSocketKey struct{}

func localPortGuard(logger *slog.Logger, addr net.Addr, next http.Handler) http.Handler {
	expectedHost := addr.String()
	expectedOrigin := "http://" + expectedHost
	var protection http.CrossOriginProtection
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 套接字访问权限由监听器保障。标记来自连接，客户端无法提供。
		if r.Context().Value(localSocketKey{}) != true {
			// 绝对形式的请求目标会让 net/http 用目标地址替代 Host 头。
			if r.Host != expectedHost || r.URL.IsAbs() || r.URL.Host != "" {
				writeError(logger, w, r, invalidHost)
				return
			}
			if err := protection.Check(r); err != nil {
				writeError(logger, w, r, crossOriginRequest)
				return
			}
			// 标准库优先采用 Sec-Fetch-Site。有 Origin 时也要求它与监听来源完全相同。
			if origin := r.Header.Get("Origin"); origin != "" && origin != expectedOrigin &&
				r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
				writeError(logger, w, r, crossOriginRequest)
				return
			}
		}
		for _, line := range r.Header.Values("Upgrade") {
			for protocol := range strings.SplitSeq(line, ",") {
				if strings.EqualFold(strings.TrimSpace(protocol), "websocket") && !allowDevelopmentHMR(r, expectedOrigin) {
					writeError(logger, w, r, upgradeNotAllowed)
					return
				}
			}
		}
		// 在经过防护和访问日志的路径里保留 net/http 的 OPTIONS * 响应。
		if r.Method == http.MethodOptions && r.RequestURI == "*" {
			w.Header().Set("Content-Length", "0")
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func setSecurityHeaders(header http.Header, nonce string) {
	for name := range header {
		if strings.HasPrefix(strings.ToLower(name), "access-control-") {
			delete(header, name)
		}
	}
	header.Set("Cross-Origin-Resource-Policy", "same-origin")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	nonceSource := "'nonce-" + nonce + "'"
	header.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' "+nonceSource+
		"; style-src 'self' "+nonceSource+"; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'")
}
