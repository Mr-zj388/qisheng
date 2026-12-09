package server

import (
	"net/http"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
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
	authenticated, err := h.login.authenticate(w, r, routeAuthPolicy{localOnly: true})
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
	includeRuntime := r.URL.Query().Get("details") == "runtime"
	for _, plugin := range list.GetPlugins() {
		item := &serverv1.InstancePluginStatus{Id: plugin.GetManifest().GetId(), State: plugin.GetState()}
		if includeRuntime {
			item.ExecutionMode, item.Pid = plugin.GetExecutionMode(), plugin.GetPid()
		} else if item.State == kernelv1.PluginState_PLUGIN_STATE_DISABLED {
			// 旧命令行严格解码枚举名，只能识别已有状态。
			item.State = kernelv1.PluginState_PLUGIN_STATE_UNLOADED
		}
		result.Plugins = append(result.Plugins, item)
	}
	w.Header().Set("Cache-Control", "no-store")
	if err := httpx.WriteJSON(w, http.StatusOK, result); err != nil {
		logger.DebugContext(r.Context(), "写入实例状态失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
}
