package auth

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	invalidClient        = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "登录客户端必须是桌面窗口、浏览器或命令行")
	invalidToken         = errs.New("UNAUTHORIZED", http.StatusUnauthorized, codes.Unauthenticated, "登录令牌无效、已使用或已过期")
	invalidSession       = errs.New("UNAUTHORIZED", http.StatusUnauthorized, codes.Unauthenticated, "请先登录奇胜")
	controlTokenRequired = errs.New("CONTROL_TOKEN_REQUIRED", http.StatusForbidden, codes.PermissionDenied,
		"控制令牌缺失或无效。请重新运行 qisheng open 或重启桌面窗口。")
)
