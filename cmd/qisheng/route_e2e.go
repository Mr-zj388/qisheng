//go:build e2e

package main

import (
	"context"
	"net/http"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/plugins/server"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func init() {
	newServer = func(version string, instance *datadir.Instance) sdk.Plugin {
		return routeProbe{Plugin: server.New(version, instance)}
	}
}

// routeProbe 为现有 headless 组合提供一条仅在端到端测试构建中可用的路由。
type routeProbe struct{ sdk.Plugin }

func (p routeProbe) Manifest() *kernelv1.Manifest {
	manifest := p.Plugin.Manifest()
	manifest.Http = &kernelv1.HTTPManifest{Enabled: true}
	manifest.Provides = append(manifest.Provides, &kernelv1.ServiceProvision{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName})
	return manifest
}

func (p routeProbe) Start(ctx context.Context, host sdk.Host) error {
	mux := http.NewServeMux()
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
