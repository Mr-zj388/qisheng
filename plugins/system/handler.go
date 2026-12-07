package system

import (
	"bytes"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	systemv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/system/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

var (
	routeNotFound    = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的系统接口或前端资源")
	methodNotAllowed = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "系统接口和前端资源只支持读取")
)

type handler struct {
	plugins kernelv1.PluginServiceClient
	logger  *slog.Logger
}

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/system/plugins":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			h.listPlugins(w, r)
			return
		}
	case strings.HasPrefix(r.URL.Path, assetPrefix):
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			h.serveAsset(w, r)
			return
		}
	default:
		h.writeError(w, r, routeNotFound)
		return
	}
	w.Header().Set("Allow", "GET, HEAD")
	h.writeError(w, r, methodNotAllowed)
}

func (h handler) listPlugins(w http.ResponseWriter, r *http.Request) {
	list, err := h.plugins.ListPlugins(r.Context(), &kernelv1.ListPluginsRequest{})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	result := &systemv1.ListPluginsResponse{Plugins: make([]*systemv1.PluginStatus, 0, len(list.GetPlugins()))}
	for _, plugin := range list.GetPlugins() {
		manifest := plugin.GetManifest()
		result.Plugins = append(result.Plugins, &systemv1.PluginStatus{
			Id: manifest.GetId(), DisplayName: manifest.GetDisplayName(),
			Description: manifest.GetDescription(), Version: manifest.GetVersion(),
			State: plugin.GetState(), Dependencies: plugin.GetDependencies(),
			StateChanges: plugin.GetStateChanges(),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := httpx.WriteJSON(w, http.StatusOK, result); err != nil {
		h.writeError(w, r, err)
	}
}

func (h handler) serveAsset(w http.ResponseWriter, r *http.Request) {
	name, ok := strings.CutPrefix(r.URL.Path, assetPrefix+"assets/")
	if !ok || !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
		h.writeError(w, r, routeNotFound)
		return
	}
	data, err := site.ReadFile("site/dist/assets/" + name)
	if errors.Is(err, fs.ErrNotExist) {
		h.writeError(w, r, routeNotFound)
		return
	}
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}

func (h handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errs.FromGRPC(err); !ok {
		h.logger.ErrorContext(r.Context(), "处理系统请求失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
	if err := httpx.WriteError(w, r, err); err != nil {
		h.logger.DebugContext(r.Context(), "写入系统错误响应失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
}
