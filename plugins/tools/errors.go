package tools

import (
	"net/http"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	errCallIDRequired    = errs.New("TOOL_CALL_ID_REQUIRED", http.StatusUnprocessableEntity, codes.InvalidArgument, "工具调用 ID 不能为空")
	errCallIDDuplicate   = errs.New("TOOL_CALL_ID_DUPLICATE", http.StatusUnprocessableEntity, codes.InvalidArgument, "同一批次中的工具调用 ID 不能重复")
	errRuleSourceChanged = errs.New("APPROVAL_RULE_SOURCE_CHANGED", http.StatusConflict, codes.FailedPrecondition, "工具来源已变化，请重新审批")
	errSpillCorrupt      = errs.New("TOOL_SPILL_CORRUPT", http.StatusInternalServerError, codes.DataLoss, "工具全文校验失败")
	errSpillInvalid      = errs.New("TOOL_SPILL_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "工具全文引用无效")
	errInvalidJSON       = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "无法解析工具设置")
	errModeInvalid       = errs.New("APPROVAL_MODE_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "请选择有效的审批模式")
	errRouteNotFound     = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到工具接口或前端资源")
	errRuleInvalid       = errs.New("APPROVAL_RULE_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "请选择有效的主机、工具或 MCP 服务")
	errRuleNotFound      = errs.New("APPROVAL_RULE_NOT_FOUND", http.StatusNotFound, codes.NotFound, "放行规则不存在")
	errUserRequired      = errs.New("FORBIDDEN", http.StatusForbidden, codes.PermissionDenied, "工具设置仅允许已登录用户操作")
	errProtocol          = errs.New("TOOL_PROTOCOL_INVALID", http.StatusBadGateway, codes.FailedPrecondition, "工具提供方返回了未声明的目的地或无效结果")
	errDeclaration       = errs.New("TOOL_DECLARATION_INVALID", http.StatusConflict, codes.FailedPrecondition, "工具清单声明无效或使用了保留的命名空间")
	errUndeclared        = errs.New("TOOL_UNDECLARED", http.StatusForbidden, codes.PermissionDenied, "提供方试图注册清单未声明的工具")
	errConflict          = errs.New("TOOL_NAME_CONFLICT", http.StatusConflict, codes.AlreadyExists, "多个内置工具使用了相同名称")
)

// 提供方和存储服务的消息、错误链和 gRPC 详情都可能携带句柄。用状态码和固定文案重建错误。
func executionError(err error, message string) error {
	if code, ok := err.(storage.DelegateError); ok && code != 0 {
		return status.Error(codes.Code(code), message)
	}
	if st, ok := status.FromError(err); ok {
		// 输出超限是调用方需要识别的业务错误，重新生成本地详情，不复制提供方的元数据。
		for _, detail := range st.Details() {
			if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() == "TOOL_OUTPUT_TOO_LARGE" {
				return errs.New(info.GetReason(), http.StatusBadGateway, st.Code(), "单次工具文本输出过大")
			}
		}
		// 进程外 Protobuf 对非法字符串只返回 Unknown，保留已有的编码错误标识。
		if st.Code() == codes.Unknown && strings.Contains(st.Message(), "invalid UTF-8") {
			message = "工具传输包含非法字符（invalid UTF-8）"
		}
		return status.Error(st.Code(), message)
	}
	code := status.FromContextError(err).Code()
	if code == codes.Unknown {
		code = codes.Internal
	}
	return status.Error(code, message)
}
