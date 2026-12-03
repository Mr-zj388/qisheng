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
	r, err = h.login.authenticate(w, r, isPublicPath(manifest, path), slices.Contains(manifest.GetHttp().GetLocalSocketPaths(), path))
	if err != nil {
		// 认证失败时 authenticate 不替换原请求。
		writeError(logger, w, r, err)
		return
	}
	if manifest == nil {
		writeError(logger, w, r, routeNotFound)
		return
	}
	providers, err := h.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		writeError(logger, w, r, err)
		return
	}
	for _, provider := range providers {
		if provider.PluginID == manifest.GetId() {
			httpx.RouteHandler(serverv1.NewRouteProviderClient(provider.Conn), logger).ServeHTTP(w, r)
			return
		}
	}
	writeError(logger, w, r, routeUnavailable)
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

	// 清单定义路由归属。运行状态由本次请求实际拿到的提供方决定。
	listed, err := plugins.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
	if err != nil {
		return nil, err
	}
	for _, plugin := range listed.GetPlugins() {
		manifest := plugin.GetManifest()
		if manifest.GetId() != id {
			continue
		}
		if namespace == "api" && manifest.GetHttp().GetEnabled() {
			return manifest, nil
		}
		if namespace != "api" && slices.ContainsFunc(manifest.GetProvides(), func(service *kernelv1.ServiceProvision) bool {
			return service.GetServiceName() == serverv1.RouteProvider_ServiceDesc.ServiceName
		}) {
			return manifest, nil
		}
		break
	}
	return nil, nil
}
