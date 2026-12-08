package system

import (
	"net/http"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	systemv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/system/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func (h handler) controlPlugin(w http.ResponseWriter, r *http.Request) error {
	pluginID, action, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, pluginsPath+"/"), "/")
	if pluginID == "" || action == "" || strings.Contains(action, "/") {
		return routeNotFound
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		return methodNotAllowed
	}
	ctx := r.Context()
	if sdk.CallerID(ctx) != "server" || sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return controlUserRequired
	}
	var data proto.Message
	var err error
	switch action {
	case "preview-disable":
		preview, previewErr := h.control.PreviewDisablePlugin(ctx, &kernelv1.PreviewDisablePluginRequest{PluginId: pluginID})
		err = previewErr
		data = &systemv1.PreviewDisablePluginResponse{AffectedPluginIds: preview.GetAffectedPluginIds()}
	case "disable":
		_, err = h.control.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: pluginID})
	case "enable":
		_, err = h.control.EnablePlugin(ctx, &kernelv1.EnablePluginRequest{PluginId: pluginID})
	case "retry":
		_, err = h.control.RestartPlugin(ctx, &kernelv1.RestartPluginRequest{PluginId: pluginID})
	default:
		return routeNotFound
	}
	if status.Code(err) == codes.NotFound {
		return pluginNotFound
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, data)
}
