package models

import (
	"net/http"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errForbidden        = errs.New("FORBIDDEN", http.StatusForbidden, codes.PermissionDenied, "只有用户可以登记模型服务")
	errRouteNotFound    = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "模型接口不存在")
	errMethodNotAllowed = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "请求方法不受支持")
	errInvalidJSON      = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "请求须包含有效的模型服务 JSON")
	errInvalidProvider  = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请填写服务名称、HTTP(S) 地址、Chat Completions 协议和模型 ID")
	errInvalidKey       = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "API Key 含有无效字符")
	errModelRequired    = errs.New(commonv1.ModelErrorCode_MODEL_NOT_FOUND.String(), http.StatusNotFound, codes.NotFound, "请先登记一个模型服务")
	errModelNotFound    = errs.New(commonv1.ModelErrorCode_MODEL_NOT_FOUND.String(), http.StatusNotFound, codes.NotFound, "所选模型不存在")

	errInvalidChat         = errs.New(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST.String(), http.StatusUnprocessableEntity, codes.InvalidArgument, "请求了模型不支持的能力或输出长度")
	errProviderUnavailable = errs.New(commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR.String(), http.StatusServiceUnavailable, codes.Unavailable, "模型协议的提供方暂不可用")
)
