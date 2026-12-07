package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/sdk"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	listenAddress     = "127.0.0.1:0"
	readHeaderTimeout = 5 * time.Second
	shutdownTimeout   = 5 * time.Second
)

type plugin struct {
	version  string
	dataDir  string
	instance *datadir.Instance
}

type config struct {
	ReadHeaderTimeoutMS int32 `json:"readHeaderTimeoutMs,omitempty" jsonschema:"读取 HTTP 请求头的超时时间（毫秒），默认 5000"`
}

var configSchema = func() *structpb.Struct {
	schema, err := jsonschema.For[config](nil)
	if err != nil {
		panic(err)
	}
	timeout := schema.Properties["readHeaderTimeoutMs"]
	timeout.Minimum = new(float64(1))
	timeout.Maximum = new(float64(math.MaxInt32))
	result, err := sdk.ConfigSchema(schema)
	if err != nil {
		panic(err)
	}
	return result
}()

// New 创建本机 HTTP 服务插件。
func New(version, dataDir string, instance *datadir.Instance) sdk.Plugin {
	return &plugin{version: version, dataDir: dataDir, instance: instance}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:           "server",
		Version:      p.version,
		DisplayName:  "HTTP 服务",
		Description:  "提供本机 HTTP 接口",
		ConfigSchema: proto.CloneOf(configSchema),
		Permissions:  &kernelv1.Permissions{SetRequester: true},
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: serverv1.HTTPService_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
			{ServiceName: authv1.LoginSessionService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName, Optional: true},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	return p.start(ctx, host, (&net.ListenConfig{}).Listen)
}

func (p *plugin) start(ctx context.Context, host sdk.Host, listen func(context.Context, string, string) (net.Listener, error)) error {
	cfg := config{ReadHeaderTimeoutMS: int32(readHeaderTimeout / time.Millisecond)}
	if err := host.Config(&cfg); err != nil {
		return err
	}
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("获取插件清单服务: %w", err)
	}
	plugins := kernelv1.NewPluginServiceClient(conn)
	sessionConn, err := host.Dependency(authv1.LoginSessionService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("获取登录会话服务: %w", err)
	}
	frontend, err := newDevelopmentFrontend(host.Logger())
	if err != nil {
		return err
	}
	host.Defer(frontend.close)
	listener, err := listen(ctx, "tcp4", listenAddress)
	if err != nil {
		return fmt.Errorf("监听本机 HTTP 端口: %w", err)
	}
	listeners := []net.Listener{listener}
	if p.instance != nil {
		local, err := p.instance.Listen()
		if err != nil {
			return errors.Join(err, listener.Close())
		}
		if err := p.instance.PublishHTTPPort(listener.Addr().(*net.TCPAddr).Port); err != nil {
			return errors.Join(err, listener.Close(), local.Close())
		}
		listeners = append(listeners, local)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("GET /readyz", readinessHandler(plugins))
	probeMethodNotAllowed := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(host.Logger(), w, r, methodNotAllowed)
	}
	mux.HandleFunc("/healthz", probeMethodNotAllowed)
	mux.HandleFunc("/readyz", probeMethodNotAllowed)
	login := loginHandler{
		host: host, sessions: authv1.NewLoginSessionServiceClient(sessionConn),
		cookieName: loginCookieName(p.dataDir), origin: "http://" + listener.Addr().String(),
	}
	serverv1.RegisterHTTPServiceServer(host, httpService{origin: login.origin})
	mux.HandleFunc("POST /login", login.exchangeLoginToken)
	mux.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		writeError(host.Logger(), w, r, methodNotAllowed)
	})
	if p.instance != nil {
		mux.Handle("/api/server/status", instanceStatusHandler{
			login: login, plugins: plugins, profile: p.instance.Profile(),
			version: p.version, port: listener.Addr().(*net.TCPAddr).Port,
		})
	}
	mux.Handle("/", frontend.wrap(login, plugins, routeHandler{host: host, plugins: plugins, login: login}))
	server := newHTTPServer(host.Logger(), listener, mux)
	server.ReadHeaderTimeout = time.Duration(cfg.ReadHeaderTimeoutMS) * time.Millisecond
	for _, l := range listeners {
		host.Go(func(context.Context) error {
			if err := server.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("运行本机 HTTP 服务 %s: %w", l.Addr(), err)
			}
			return nil
		})
	}
	// 先关闭监听并排空请求，再等待 Serve 返回。
	host.Defer(func() error {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		err := server.Shutdown(shutdownCtx)
		if err != nil {
			err = fmt.Errorf("关闭本机 HTTP 服务: %w", errors.Join(err, server.Close()))
		}
		if p.instance != nil {
			err = errors.Join(err, p.instance.PublishHTTPPort(0))
		}
		return err
	})
	host.Logger().Info("HTTP 服务已监听", "addr", listener.Addr().String())
	return nil
}

func readinessHandler(plugins kernelv1.PluginServiceClient) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ready, err := plugins.GetReadiness(r.Context(), &kernelv1.GetReadinessRequest{})
		if r.Context().Err() != nil {
			return
		}
		if err != nil || !ready.GetReady() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}

func newHTTPServer(logger *slog.Logger, listener net.Listener, handler http.Handler) *http.Server {
	return &http.Server{
		Handler: accessLog(logger, listener.Addr().String(), localPortGuard(logger, listener.Addr(), handler)),
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			if conn.LocalAddr().Network() == "unix" {
				return context.WithValue(ctx, localSocketKey{}, true)
			}
			return ctx
		},
		ReadHeaderTimeout:            readHeaderTimeout,
		ErrorLog:                     slog.NewLogLogger(logger.Handler(), slog.LevelError),
		DisableGeneralOptionsHandler: true,
	}
}
