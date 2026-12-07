package server

import (
	"log/slog"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

var (
	routeNotFound      = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的路由")
	routeUnavailable   = errs.New("SERVICE_UNAVAILABLE", http.StatusServiceUnavailable, codes.Unavailable, "插件暂不可用")
	methodNotAllowed   = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "路由不支持此请求方法")
	upgradeNotAllowed  = errs.New("WEBSOCKET_UNSUPPORTED", http.StatusBadRequest, codes.InvalidArgument, "不支持 WebSocket 升级")
	invalidHost        = errs.New("INVALID_HOST", http.StatusBadRequest, codes.InvalidArgument, "请求的 Host 与本机监听地址不符")
	crossOriginRequest = errs.New("CROSS_ORIGIN_REQUEST", http.StatusForbidden, codes.PermissionDenied, "不允许跨源请求改动数据")
	loginRequired      = errs.New("UNAUTHORIZED", http.StatusUnauthorized, codes.Unauthenticated, "请先登录奇胜")
)

func writeError(logger *slog.Logger, w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return
	}
	if _, ok := errs.FromGRPC(err); !ok {
		logger.ErrorContext(r.Context(), "处理 HTTP 请求失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
	if err := httpx.WriteError(w, r, err); err != nil {
		logger.DebugContext(r.Context(), "写入 HTTP 错误响应失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
}
