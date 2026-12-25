package mcp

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
	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

const (
	serversPath      = "/api/mcp/servers"
	assetPrefix      = "/plugins/mcp/assets/"
	maxSettingsBytes = 64 << 10
)

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := h.serveHTTP(w, r); err != nil {
		if _, ok := errs.FromGRPC(err); !ok {
			h.logger.ErrorContext(r.Context(), "处理 MCP 设置失败", "error", err)
		}
		if err := httpx.WriteError(w, r, err); err != nil {
			h.logger.DebugContext(r.Context(), "写入 MCP 错误响应失败", "error", err)
		}
	}
}

func (h *handler) serveHTTP(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if sdk.CallerID(ctx) != "server" || sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return errUser
	}
	path := r.URL.Path
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == "GET" || r.Method == "HEAD" {
		if path == serversPath {
			return httpx.WriteJSON(w, 200, h.listServers())
		}
		name, ok := strings.CutPrefix(path, assetPrefix)
		if !ok || !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
			return errNotFound
		}
		data, err := site.ReadFile("site/dist/assets/" + name)
		if errors.Is(err, fs.ErrNotExist) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		return nil
	}
	if path == serversPath && r.Method == "POST" {
		var req mcpv1.CreateServerRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxSettingsBytes), &req); err != nil {
			return errInvalidJSON
		}
		created, err := h.createServer(ctx, &req)
		if err != nil {
			return err
		}
		w.Header().Set("Location", serversPath+"/"+created.GetId())
		return httpx.WriteJSON(w, http.StatusCreated, created)
	}
	suffix, ok := strings.CutPrefix(path, serversPath+"/")
	id, action, sub := strings.Cut(suffix, "/")
	if !ok || id == "" {
		return errNotFound
	}
	var err error
	switch {
	case !sub && r.Method == "PUT":
		var req mcpv1.UpdateServerRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxSettingsBytes), &req); err != nil {
			return errInvalidJSON
		}
		err = h.updateServer(ctx, id, &req)
	case !sub && r.Method == "DELETE":
		err = h.deleteServer(ctx, id)
	case sub && action == "reconnect" && r.Method == "POST":
		err = h.reconnect(id)
	default:
		return errNotFound
	}
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, 200, nil)
}
