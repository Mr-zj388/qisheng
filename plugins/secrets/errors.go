package secrets

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errCallerRequired  = errs.New("SECRET_CALLER_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "密钥服务需要插件调用方身份")
	errNameNotDeclared = errs.New("SECRET_NAME_NOT_DECLARED", http.StatusForbidden, codes.PermissionDenied, "密钥名不在调用方清单声明的范围内")
	errInvalidName     = errs.New("SECRET_INVALID_NAME", http.StatusUnprocessableEntity, codes.InvalidArgument, "密钥名必须为非空的有效 UTF-8 且不含空字符")
	errEmptyValue      = errs.New("SECRET_EMPTY_VALUE", http.StatusUnprocessableEntity, codes.InvalidArgument, "密钥值不能为空")
	errSecretExists    = errs.New("SECRET_ALREADY_EXISTS", http.StatusConflict, codes.AlreadyExists, "密钥已存在")
	errSecretNotFound  = errs.New("SECRET_NOT_FOUND", http.StatusNotFound, codes.NotFound, "密钥不存在")
)
