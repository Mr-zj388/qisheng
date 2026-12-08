//go:build e2e

package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/plugins/auth"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/server"
	"github.com/Mr-zj388/qisheng/sdk"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

var authClockOffset atomic.Int64

const (
	issueProbePath  = "/api/server/e2e-login-token"
	expireProbePath = "/api/server/e2e-expire-login-tokens"
)

func init() {
	if dns := os.Getenv("QISHENG_E2E_DNS"); dns != "" {
		// 将测试域名交给夹具解析，保留出网客户端对原始 URL 的路由判断。
		dialer := &net.Dialer{}
		net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, dns)
		}}
	}
	reportDesktopError = func(err error) { _, _ = fmt.Fprintln(os.Stderr, err) }
	newServer = func(version, dataDir string, instance *datadir.Instance) sdk.Plugin {
		return routeProbe{Plugin: server.New(version, dataDir, instance)}
	}
	newAuth = func(version string, now func() time.Time) sdk.Plugin {
		return auth.New(version, func() time.Time {
			return now().Add(time.Duration(authClockOffset.Load()))
		})
	}
	runtimeFailure := os.Getenv("QISHENG_E2E_SECRETS_FAILURE_FILE")
	startFailure := os.Getenv("QISHENG_E2E_SECRETS_START_FAILURE_FILE")
	if runtimeFailure != "" || startFailure != "" {
		newSecrets = func(version string) sdk.Plugin {
			return secretsFailureProbe{Plugin: secrets.New(version), runtimeFailure: runtimeFailure, startFailure: startFailure}
		}
	}
	if os.Getenv("QISHENG_E2E_CAPTURE_BROWSER_URL") == "1" {
		openBrowser = func(target string) error {
			_, err := fmt.Fprintln(os.Stdout, target)
			return err
		}
	}
}

// secretsFailureProbe 支持单次运行故障和持续启动故障，供浏览器验证两种恢复路径。
type secretsFailureProbe struct {
	sdk.Plugin
	runtimeFailure string
	startFailure   string
}

func (p secretsFailureProbe) Start(ctx context.Context, host sdk.Host) error {
	if p.startFailure != "" {
		_, err := os.Stat(p.startFailure)
		if err == nil {
			return errors.New("测试密钥插件启动故障")
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("读取测试启动故障信号: %w", err)
		}
	}
	if err := p.Plugin.Start(ctx, host); err != nil {
		return err
	}
	if p.runtimeFailure == "" {
		return nil
	}
	host.Go(func(ctx context.Context) error {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				err := os.Remove(p.runtimeFailure)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return fmt.Errorf("消费测试故障信号: %w", err)
				}
				return errors.New("测试密钥插件运行故障")
			}
		}
	})
	return nil
}

// routeProbe 为现有 headless 组合提供一条仅在端到端测试构建中可用的路由。
type routeProbe struct{ sdk.Plugin }

func (p routeProbe) Manifest() *kernelv1.Manifest {
	manifest := p.Plugin.Manifest()
	manifest.Http = &kernelv1.HTTPManifest{Enabled: true, PublicPaths: []string{issueProbePath, expireProbePath}}
	manifest.Provides = append(manifest.Provides, &kernelv1.ServiceProvision{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName})
	manifest.Dependencies = append(manifest.Dependencies, &kernelv1.ServiceDependency{ServiceName: authv1.LoginTokenService_ServiceDesc.ServiceName})
	return manifest
}

func (p routeProbe) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(authv1.LoginTokenService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	issuer := authv1.NewLoginTokenServiceClient(conn)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+issueProbePath, func(w http.ResponseWriter, r *http.Request) {
		client := commonv1.ClientKind_CLIENT_KIND_BROWSER
		if r.URL.Query().Get("client") == "desktop" {
			client = commonv1.ClientKind_CLIENT_KIND_DESKTOP
		}
		token, err := issuer.IssueLoginToken(r.Context(), &authv1.IssueLoginTokenRequest{Client: client})
		if err != nil {
			_ = httpx.WriteError(w, r, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if err := httpx.WriteJSON(w, http.StatusOK, token); err != nil {
			host.Logger().DebugContext(r.Context(), "写入测试令牌失败", "error", err)
		}
	})
	mux.HandleFunc("POST "+expireProbePath, func(w http.ResponseWriter, r *http.Request) {
		authClockOffset.Add(int64(30 * time.Second))
		if err := httpx.WriteJSON(w, http.StatusOK, nil); err != nil {
			host.Logger().DebugContext(r.Context(), "写入测试时钟响应失败", "error", err)
		}
	})
	mux.HandleFunc("GET /api/server/requester-probe", func(w http.ResponseWriter, r *http.Request) {
		if err := httpx.WriteJSON(w, http.StatusOK, sdk.Requester(r.Context())); err != nil {
			host.Logger().DebugContext(r.Context(), "写入请求者响应失败", "error", err)
		}
	})
	mux.HandleFunc("GET /api/server/route-probe", func(w http.ResponseWriter, r *http.Request) {
		if err := httpx.WriteJSON(w, http.StatusOK, wrapperspb.String(r.URL.Query().Get("message"))); err != nil {
			host.Logger().DebugContext(r.Context(), "写入探针响应失败", "error", err)
		}
	})
	mux.HandleFunc("POST /api/server/route-probe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src *")
		w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
		w.Header().Set("X-Content-Type-Options", "invalid")
		w.Header().Set("Referrer-Policy", "unsafe-url")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if err := httpx.WriteJSON(w, http.StatusOK, wrapperspb.String(httpx.CSPNonce(r))); err != nil {
			host.Logger().DebugContext(r.Context(), "写入探针响应失败", "error", err)
		}
	})
	httpx.RegisterRouteProvider(host, mux)
	return p.Plugin.Start(ctx, host)
}
