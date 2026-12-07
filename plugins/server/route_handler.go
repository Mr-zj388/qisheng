package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type routeHandler struct {
	host    sdk.Host
	plugins kernelv1.PluginServiceClient
	login   loginHandler
}

func (h routeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	logger := h.host.Logger()
	path := r.URL.EscapedPath()
	manifest, err := routeManifest(r.Context(), h.plugins, path)
	if err != nil {
		writeError(logger, w, r, err)
		return
	}
	var route grpc.ClientConnInterface
	if manifest != nil {
		providers, err := h.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
		if err != nil {
			writeError(logger, w, r, err)
			return
		}
		for _, provider := range providers {
			if provider.PluginID == manifest.GetId() {
				route = provider.Conn
				break
			}
		}
	}
	r, err = h.login.authenticate(w, r, isPublicPath(manifest, path),
		slices.Contains(manifest.GetHttp().GetLocalSocketPaths(), path), manifest != nil && route == nil)
	if err != nil {
		// 认证失败时 authenticate 不替换原请求。
		writeError(logger, w, r, err)
		return
	}
	if manifest == nil {
		writeError(logger, w, r, routeNotFound)
		return
	}
	httpx.RouteHandler(serverv1.NewRouteProviderClient(route), logger).ServeHTTP(w, r)
}

// IsPublicPath 查询插件清单声明的免登录路径。path 取 URL.EscapedPath()。
func IsPublicPath(ctx context.Context, plugins kernelv1.PluginServiceClient, path string) (bool, error) {
	manifest, err := routeManifest(ctx, plugins, path)
	return isPublicPath(manifest, path), err
}

func isPublicPath(manifest *kernelv1.Manifest, path string) bool {
	return slices.Contains(manifest.GetHttp().GetPublicPaths(), path)
}

func routeManifest(ctx context.Context, plugins kernelv1.PluginServiceClient, path string) (*kernelv1.Manifest, error) {
	namespace, suffix, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	id := "shell"
	if namespace == "api" || namespace == "plugins" {
		id, _, _ = strings.Cut(suffix, "/")
	}
	if id == "" {
		return nil, nil
	}

	// 清单在内核启动时固定。运行状态由本次请求实际拿到的提供方决定。
	listed, err := plugins.GetPluginManifest(ctx, &kernelv1.GetPluginManifestRequest{PluginId: id})
	if status.Code(err) == codes.NotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	manifest := listed.GetManifest()
	if namespace == "api" && manifest.GetHttp().GetEnabled() {
		return manifest, nil
	}
	if namespace != "api" && slices.ContainsFunc(manifest.GetProvides(), func(service *kernelv1.ServiceProvision) bool {
		return service.GetServiceName() == serverv1.RouteProvider_ServiceDesc.ServiceName
	}) {
		return manifest, nil
	}
	return nil, nil
}
