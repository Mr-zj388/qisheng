package storage

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var errCallerRequired = errs.New("STORAGE_CALLER_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "存储服务需要插件调用方身份")
