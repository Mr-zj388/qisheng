package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk"
)

const (
	listenAddress     = "127.0.0.1:0"
	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 5 * time.Second
)

type plugin struct {
	version string
}

// New 创建本机 HTTP 服务插件。
func New(version string) sdk.Plugin {
	return &plugin{version: version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "server",
		Version:     p.version,
		DisplayName: "HTTP 服务",
		Description: "提供本机 HTTP 接口",
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName, Optional: true},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	return p.start(ctx, host, (&net.ListenConfig{}).Listen)
}

func (p *plugin) start(ctx context.Context, host sdk.Host, listen func(context.Context, string, string) (net.Listener, error)) error {
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("获取插件清单服务: %w", err)
	}
	plugins := kernelv1.NewPluginServiceClient(conn)
	listener, err := listen(ctx, "tcp4", listenAddress)
	if err != nil {
		return fmt.Errorf("监听本机 HTTP 端口: %w", err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ready, err := plugins.GetReadiness(r.Context(), &kernelv1.GetReadinessRequest{})
		if err != nil || !ready.GetReady() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	probeMethodNotAllowed := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(host.Logger(), w, r, methodNotAllowed)
	}
	mux.HandleFunc("/healthz", probeMethodNotAllowed)
	mux.HandleFunc("/readyz", probeMethodNotAllowed)
	mux.Handle("/", routeHandler{host: host, plugins: plugins})
	server := newHTTPServer(host.Logger(), listener, mux)
	host.Go(func(context.Context) error {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			return fmt.Errorf("运行本机 HTTP 服务: %w", err)
		}
		return nil
	})
	// 先关闭监听并排空请求，再等待 Serve 返回。
	host.Defer(func() error {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("关闭本机 HTTP 服务: %w", errors.Join(err, server.Close()))
		}
		return nil
	})
	host.Logger().Info("HTTP 服务已监听", "addr", listener.Addr().String())
	return nil
}

func newHTTPServer(logger *slog.Logger, listener net.Listener, handler http.Handler) *http.Server {
	return &http.Server{
		Handler:                      accessLog(logger, localPortGuard(logger, listener.Addr(), handler)),
		ReadHeaderTimeout:            readHeaderTimeout,
		ErrorLog:                     slog.NewLogLogger(logger.Handler(), slog.LevelError),
		DisableGeneralOptionsHandler: true,
	}
}
