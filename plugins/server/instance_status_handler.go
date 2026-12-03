package server

import (
	"net/http"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

type instanceStatusHandler struct {
	login   loginHandler
	plugins kernelv1.PluginServiceClient
	profile string
	version string
	port    int
}

func (h instanceStatusHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	logger := h.login.host.Logger()
	if r.Context().Value(localSocketKey{}) != true {
		writeError(logger, w, r, loginRequired)
		return
	}
	authenticated, err := h.login.authenticate(w, r, false)
	if err != nil {
		writeError(logger, w, r, err)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(logger, w, authenticated, methodNotAllowed)
		return
	}
	list, err := h.plugins.ListPlugins(authenticated.Context(), &kernelv1.ListPluginsRequest{})
	if err != nil {
		writeError(logger, w, authenticated, err)
		return
	}
	result := &serverv1.InstanceStatus{
		Profile: h.profile, Version: h.version, HttpPort: int32(h.port),
		Plugins: make([]*serverv1.InstancePluginStatus, 0, len(list.GetPlugins())),
	}
	for _, plugin := range list.GetPlugins() {
		result.Plugins = append(result.Plugins, &serverv1.InstancePluginStatus{
			Id: plugin.GetManifest().GetId(), State: plugin.GetState(),
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := httpx.WriteJSON(w, http.StatusOK, result); err != nil {
		logger.DebugContext(r.Context(), "写入实例状态失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
}
