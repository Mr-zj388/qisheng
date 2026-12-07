package models

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"google.golang.org/grpc/codes"
)

var (
	errForbidden            = errs.New("FORBIDDEN", http.StatusForbidden, codes.PermissionDenied, "只有用户可以管理模型服务")
	errRouteNotFound        = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "模型接口不存在")
	errMethodNotAllowed     = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "请求方法不受支持")
	errInvalidJSON          = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "请求须包含有效的模型服务 JSON")
	errInvalidProvider      = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请填写服务名称并选择受支持的协议")
	errInvalidAddress       = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请填写有效的 HTTP(S) 服务地址，地址不能包含凭据、查询参数或片段")
	errInvalidHeaders       = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "附加请求头无效或包含认证字段，请将 API Key 填在专用字段")
	errUnknownPreset        = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "所选厂商预设不存在")
	errInvalidModelID       = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请填写有效的模型 ID")
	errInvalidModel         = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请填写模型显示名和有效的排序")
	errInvalidPage          = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "分页参数无效")
	errInvalidCapabilities  = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请填写有效的上下文窗口、输出上限及思考档位")
	errInvalidCompatibility = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "兼容开关名称或取值无效")
	errProviderNotFound     = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "模型服务不存在")
	errInvalidKey           = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "API Key 含有无效字符")
	errInvalidRetryPolicy   = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "输出前重试次数须为 0 至 4，输出后须为 0 至 5")
	errModelRequired        = errs.New(commonv1.ModelErrorCode_MODEL_NOT_FOUND.String(), http.StatusNotFound, codes.NotFound, "请先登记一个模型服务")
	errModelNotFound        = errs.New(commonv1.ModelErrorCode_MODEL_NOT_FOUND.String(), http.StatusNotFound, codes.NotFound, "所选模型不存在，请检查模型服务中的模型 ID")

	errInvalidChat         = errs.New(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST.String(), http.StatusUnprocessableEntity, codes.InvalidArgument, "请求了模型不支持的能力或输出长度，请检查模型选项")
	errProviderUnavailable = errs.New(commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR.String(), http.StatusServiceUnavailable, codes.Unavailable, "模型协议的提供方暂不可用")
	errCircuitOpen         = errs.New(commonv1.ModelErrorCode_MODEL_CIRCUIT_OPEN.String(), http.StatusServiceUnavailable, codes.Unavailable, "模型服务连续失败，后台请求暂缓，请稍后再试")

	errThinkingBudgetVariable = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "思考模板暂不支持 thinking.budget 变量")
)
