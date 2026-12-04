//go:build dev

package server

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/Mr-zj388/qisheng/internal/devweb"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

type developmentFrontend struct {
	proxy    *httputil.ReverseProxy
	lifetime context.Context
	cancel   context.CancelFunc
}

func newDevelopmentFrontend(logger *slog.Logger) (developmentFrontend, error) {
	origin, err := devweb.Origin()
	if err != nil || origin == "" {
		return developmentFrontend{}, err
	}
	upstream, err := url.Parse(origin)
	if err != nil {
		return developmentFrontend{}, err
	}
	lifetime, cancel := context.WithCancel(context.Background())
	return developmentFrontend{
		lifetime: lifetime,
		cancel:   cancel,
		proxy: &httputil.ReverseProxy{
			//egress:exempt Vite 转发固定连接到本机开发服务器。
			Transport: &http.Transport{},
			Rewrite: func(req *httputil.ProxyRequest) {
				req.SetURL(upstream)
				req.Out.Header.Del("Cookie")
				req.Out.Header.Del("Authorization")
				req.Out.Header.Del(httpx.CSPNonceHeader)
				req.Out.Header.Del(httpx.RequestIDHeader)
			},
			ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
				logger.DebugContext(r.Context(), "转发 Vite 请求失败", "error", err)
				writeError(logger, w, r, errs.New("VITE_UNAVAILABLE", http.StatusBadGateway, codes.Unavailable, "Vite 开发服务器不可用"))
			},
			ModifyResponse: func(res *http.Response) error {
				res.Header.Del("Set-Cookie")
				if strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
					return fmt.Errorf("开发页面入口需经外壳渲染")
				}
				return nil
			},
		},
	}, nil
}

func (f developmentFrontend) close() error {
	if f.proxy != nil {
		f.cancel()
		f.proxy.Transport.(*http.Transport).CloseIdleConnections()
	}
	return nil
}

func (f developmentFrontend) wrap(login loginHandler, next http.Handler) http.Handler {
	if f.proxy == nil {
		return next
	}
	logger := login.host.Logger()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, devAsset := strings.CutPrefix(r.URL.Path, devweb.Base)
		var pluginSource string
		switch r.URL.Path {
		case devweb.SystemEntry:
			pluginSource = devweb.SystemSources
		case devweb.EgressEntry:
			pluginSource = devweb.EgressSources
		}
		if !devAsset && pluginSource == "" {
			next.ServeHTTP(w, r)
			return
		}
		hmr := allowDevelopmentHMR(r, login.origin)
		if len(r.Header.Values("Upgrade")) != 0 && !hmr {
			writeError(logger, w, r, upgradeNotAllowed)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeError(logger, w, r, methodNotAllowed)
			return
		}
		if r.URL.RawPath != "" || (!hmr && pluginSource == "" && !isDevelopmentAsset(path)) {
			writeError(logger, w, r, routeNotFound)
			return
		}
		protected := pluginSource != "" || strings.HasPrefix(r.URL.Path, devweb.SystemSources) ||
			strings.HasPrefix(r.URL.Path, devweb.EgressSources)
		r, err := login.authenticate(w, r, !protected, false)
		if err != nil {
			writeError(logger, w, r, err)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		// http.Server.Shutdown 不会关闭已升级的连接。
		stop := context.AfterFunc(f.lifetime, cancel)
		defer stop()
		r = r.Clone(ctx)
		if pluginSource != "" {
			// 清单入口沿用本插件的 JavaScript 路径，Vite 从 TypeScript 源码提供响应。
			r.URL.Path = pluginSource + "index.ts"
		}
		f.proxy.ServeHTTP(w, r)
	})
}

func isDevelopmentAsset(path string) bool {
	if path == "@react-refresh" {
		return true
	}
	for _, prefix := range []string{
		"@vite/", "@id/", "node_modules/", "gen/ts/", "web/packages/ui-sdk/",
		"plugins/shell/web/src/", "plugins/system/web/src/", "plugins/egress/web/src/",
	} {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return false
}

func allowDevelopmentHMR(r *http.Request, origin string) bool {
	upstream, _ := devweb.Origin()
	return upstream != "" && r.Context().Value(localSocketKey{}) != true &&
		r.Method == http.MethodGet && r.URL.EscapedPath() == devweb.HMRPath &&
		strings.EqualFold(r.Header.Get("Upgrade"), "websocket") &&
		r.Header.Get("Sec-WebSocket-Protocol") == "vite-hmr" && r.Header.Get("Origin") == origin
}

func applyDevelopmentCSP(headers http.Header, host string) {
	if origin, _ := devweb.Origin(); origin != "" && strings.HasPrefix(headers.Get("Content-Type"), "text/html") {
		headers.Set("Content-Security-Policy", headers.Get("Content-Security-Policy")+
			"; connect-src 'self' ws://"+host+devweb.HMRPath)
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffer, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err == nil {
		w.code = http.StatusSwitchingProtocols
		setSecurityHeaders(w.Header(), w.cspNonce)
	}
	return conn, buffer, err
}
