package tools

import (
	"net/http"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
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

// 提供方可能在流错误中回显已经发送的图片句柄。此时只保留状态码。
func redactImageError(err error, images []*toolsv1.ToolImage) error {
	for _, image := range images {
		if strings.Contains(err.Error(), image.GetHandle()) {
			return status.Error(status.Code(err), "工具图片传输失败")
		}
	}
	return err
}
