package kernel

import (
	"fmt"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var internalError = errs.New("INTERNAL_ERROR", http.StatusInternalServerError, codes.Internal, "内部错误")

func undeclaredDependency(name string) *errs.Error {
	return errs.New("SERVICE_DEPENDENCY_UNDECLARED", http.StatusForbidden, codes.PermissionDenied,
		fmt.Sprintf("插件未声明依赖服务 %q", name))
}

func wrongServiceKind(name, kind, method string) *errs.Error {
	return errs.New("SERVICE_KIND_MISMATCH", http.StatusBadRequest, codes.FailedPrecondition,
		fmt.Sprintf("服务 %q 是%s，请使用 host.%s", name, kind, method))
}

func unavailableService(name, detail string) *errs.Error {
	return errs.New("SERVICE_UNAVAILABLE", http.StatusServiceUnavailable, codes.Unavailable,
		fmt.Sprintf("服务 %q 不可用：%s", name, detail))
}
