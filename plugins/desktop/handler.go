package desktop

import (
	"log/slog"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

type activateHandler struct {
	activate chan<- struct{}
	logger   *slog.Logger
}

func (h activateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	requester := sdk.Requester(ctx)
	var err error
	switch {
	case r.URL.EscapedPath() != activatePath:
		err = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的桌面接口")
	case sdk.CallerID(ctx) != "server" || requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER ||
		requester.GetClient() != commonv1.ClientKind_CLIENT_KIND_CLI:
		err = errs.New("UNAUTHORIZED", http.StatusUnauthorized, codes.Unauthenticated, "激活窗口需要本机套接字")
	case r.Method != http.MethodPost:
		w.Header().Set("Allow", "POST")
		err = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "激活窗口需要 POST")
	default:
		select {
		case h.activate <- struct{}{}:
		default: // 尚有激活请求待处理，同一次显示窗口即可满足。
		}
		if err := httpx.WriteJSON(w, http.StatusOK, nil); err != nil {
			h.logger.DebugContext(ctx, "写入窗口激活响应失败", "error", err)
		}
		return
	}
	if err := httpx.WriteError(w, r, err); err != nil {
		h.logger.DebugContext(ctx, "写入桌面接口错误响应失败", "error", err)
	}
}
