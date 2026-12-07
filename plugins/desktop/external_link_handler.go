package desktop

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

const maxExternalLinkRequestBytes = 8 << 10

var windowUnavailable = errs.New("DESKTOP_UNAVAILABLE", http.StatusServiceUnavailable, codes.Unavailable, "桌面窗口正在关闭，无法打开链接")

type externalLinkRequest struct {
	ctx    context.Context
	url    string
	result chan error
}

type externalLinkHandler struct {
	requests   chan<- externalLinkRequest
	windowDone <-chan struct{}
	logger     *slog.Logger
}

func (h externalLinkHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	err := h.openExternalLink(w, r)
	if err == nil {
		err = httpx.WriteJSON(w, http.StatusOK, nil)
	}
	if err != nil {
		if err := httpx.WriteError(w, r, err); err != nil {
			h.logger.DebugContext(r.Context(), "写入外部链接响应失败", "error", err)
		}
	}
}

func (h externalLinkHandler) openExternalLink(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	requester := sdk.Requester(ctx)
	if sdk.CallerID(ctx) != "server" || requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER ||
		requester.GetClient() != commonv1.ClientKind_CLIENT_KIND_DESKTOP {
		return errs.New("DESKTOP_CLIENT_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "此接口仅供桌面窗口使用")
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		return errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "打开外部链接需要 POST")
	}
	var body desktopv1.OpenExternalLinkRequest
	if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxExternalLinkRequestBytes), &body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return errs.New("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, codes.ResourceExhausted, "外部链接请求过大")
		}
		return errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "无法解析外部链接请求")
	}
	link, err := url.Parse(body.GetUrl())
	if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.Hostname() == "" {
		return errs.New("INVALID_EXTERNAL_URL", http.StatusUnprocessableEntity, codes.InvalidArgument, "外部链接必须是有效的 HTTP 或 HTTPS 地址")
	}

	pending := externalLinkRequest{ctx: ctx, url: link.String(), result: make(chan error, 1)}
	select {
	case h.requests <- pending:
	case <-ctx.Done():
		return ctx.Err()
	case <-h.windowDone:
		return windowUnavailable
	}
	select {
	case err := <-pending.result:
		if err != nil && ctx.Err() == nil && !errors.Is(err, windowUnavailable) {
			h.logger.ErrorContext(ctx, "打开系统浏览器失败", "error", err)
			return errs.New("OPEN_EXTERNAL_LINK_FAILED", http.StatusInternalServerError, codes.Internal, "无法打开系统默认浏览器")
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-h.windowDone:
		return windowUnavailable
	}
}
