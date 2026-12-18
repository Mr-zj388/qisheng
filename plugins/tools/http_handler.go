package tools

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/proto"
)

const (
	apiPath          = "/api/tools"
	rulesPath        = apiPath + "/approval-rules"
	assetPrefix      = "/plugins/tools/assets/"
	maxSettingsBytes = 4096
)

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h.serveHTTP(w, r); err != nil {
		if _, ok := errs.FromGRPC(err); !ok {
			h.host.Logger().ErrorContext(r.Context(), "处理工具请求失败", "error", err)
		}
		if err := httpx.WriteError(w, r, err); err != nil {
			h.host.Logger().DebugContext(r.Context(), "写入工具错误响应失败", "error", err)
		}
	}
}

func (h *handler) serveHTTP(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if sdk.CallerID(ctx) != "server" || sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return errUserRequired
	}
	path := r.URL.Path
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	w.Header().Set("Cache-Control", "no-store")
	var response proto.Message
	var err error
	switch {
	case read && path == apiPath:
		response, err = h.ListTools(ctx, &toolsv1.ListToolsRequest{})
	case read && path == apiPath+"/settings":
		response, err = h.GetDefaultApprovalMode(ctx, &toolsv1.GetDefaultApprovalModeRequest{})
	case r.Method == http.MethodPut && path == apiPath+"/settings":
		var req toolsv1.UpdateDefaultApprovalModeRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxSettingsBytes), &req); err != nil {
			return errInvalidJSON
		}
		if req.GetMode() < request || req.GetMode() > fullAccess {
			return errModeInvalid
		}
		err = h.updateDefaultMode(ctx, req.GetMode())
	case read && path == rulesPath:
		response, err = h.ListApprovalRules(ctx, &toolsv1.ListApprovalRulesRequest{})
	case r.Method == http.MethodDelete && strings.HasPrefix(path, rulesPath+"/"):
		_, err = h.DeleteApprovalRule(ctx, &toolsv1.DeleteApprovalRuleRequest{Id: strings.TrimPrefix(path, rulesPath+"/")})
	case read && strings.HasPrefix(path, assetPrefix):
		name := strings.TrimPrefix(path, assetPrefix)
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
			return errRouteNotFound
		}
		data, err := site.ReadFile("site/dist/assets/" + name)
		if errors.Is(err, fs.ErrNotExist) {
			return errRouteNotFound
		}
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		return nil
	default:
		return errRouteNotFound
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, response)
}
