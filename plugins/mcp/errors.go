package mcp

import (
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errDefinitionChanged = errs.New("TOOL_DEFINITION_CHANGED", 409, codes.FailedPrecondition, "MCP 工具定义已变化，请重新评估并审批")
	errServerMissing     = errs.New("MCP_SERVER_NOT_FOUND", 404, codes.NotFound, "找不到 MCP 服务")
	errDisabled          = errs.New("MCP_SERVER_DISABLED", 409, codes.FailedPrecondition, "请先启用 MCP 服务")
	errInvalidJSON       = errs.New("INVALID_JSON", 400, codes.InvalidArgument, "无法解析 MCP 设置")
	errConfig            = errs.New("MCP_CONFIG_INVALID", 422, codes.InvalidArgument, "请检查服务名称、本机命令及环境变量或 HTTP(S) 地址，地址不能包含用户信息或片段")
	errCredentials       = errs.New("MCP_CREDENTIALS_INVALID", 422, codes.InvalidArgument, "请检查令牌和自定义请求头，修改地址时请清除或重新填写凭据")
	errUser              = errs.New("FORBIDDEN", 403, codes.PermissionDenied, "MCP 设置仅允许已登录用户操作")
	errNotFound          = errs.New("NOT_FOUND", 404, codes.NotFound, "找不到 MCP 接口或前端资源")
)
