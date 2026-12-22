package agents

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

const (
	defaultAgentPath     = "/api/agents/default"
	assetPrefix          = "/plugins/agents/assets/"
	maxAgentRequestBytes = 64 << 10
)

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h.serveHTTP(w, r); err != nil {
		if _, ok := errs.FromGRPC(err); !ok {
			h.logger.ErrorContext(r.Context(), "处理智能体请求失败", "error", err)
		}
		if err := httpx.WriteError(w, r, err); err != nil {
			h.logger.DebugContext(r.Context(), "写入智能体错误响应失败", "error", err)
		}
	}
}

func (h *handler) serveHTTP(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if sdk.CallerID(ctx) != "server" || sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return errUserRequired
	}
	switch {
	case r.URL.Path == "/api/agents/control/default/approval-mode":
		if r.Method != http.MethodPut {
			return errMethodNotAllowed
		}
		var request agentsv1.SetDefaultApprovalModeRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxAgentRequestBytes), &request); err != nil || request.Mode == nil || request.GetMode() < 0 || request.GetMode() > commonv1.ApprovalMode_APPROVAL_MODE_FULL_ACCESS {
			return errInvalidJSON
		}
		if _, err := h.db.Write.ExecContext(ctx, "UPDATE agents SET approval_mode=? WHERE id=?", request.GetMode(), defaultAgentID); err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, nil)
	case r.URL.Path == defaultAgentPath:
		w.Header().Set("Cache-Control", "no-store")
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			response, err := h.GetDefaultAgent(ctx, &agentsv1.GetDefaultAgentRequest{})
			if err != nil {
				return err
			}
			return httpx.WriteJSON(w, http.StatusOK, response)
		case http.MethodPut:
			var request agentsv1.UpdateDefaultAgentRequest
			if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxAgentRequestBytes), &request); err != nil {
				if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
					return errRequestTooLarge
				}
				return errInvalidJSON
			}
			if request.SystemPrompt == nil {
				return errPromptRequired
			}
			if err := updateDefaultAgent(ctx, h.db, request.GetSystemPrompt()); err != nil {
				return err
			}
			return httpx.WriteJSON(w, http.StatusOK, nil)
		default:
			w.Header().Set("Allow", "GET, HEAD, PUT")
			return errMethodNotAllowed
		}
	case strings.HasPrefix(r.URL.Path, assetPrefix):
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			return errMethodNotAllowed
		}
		name := strings.TrimPrefix(r.URL.Path, assetPrefix)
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
}
