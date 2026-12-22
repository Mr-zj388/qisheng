package exa

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errQuery            = errs.New("EXA_QUERY_REQUIRED", http.StatusUnprocessableEntity, codes.InvalidArgument, "搜索词不能为空")
	errForbidden        = errs.New("FORBIDDEN", http.StatusForbidden, codes.PermissionDenied, "Exa 设置仅允许已登录用户操作")
	errNotFound         = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到 Exa 接口")
	errInvalidJSON      = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "无法解析 Exa 设置")
	errInvalidKey       = errs.New("EXA_KEY_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "API Key 格式无效")
	errInvalidEndpoint  = errs.New("EXA_ENDPOINT_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "请填写无凭据、查询串和片段的 HTTP 或 HTTPS 网址作为 Exa 端点")
	errInsecureEndpoint = errs.New("EXA_ENDPOINT_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "非回环地址的 Exa 端点必须使用 HTTPS")
	errDisconnected     = errs.New("EXA_DISCONNECTED", http.StatusBadGateway, codes.Unavailable, "Exa 连接已断开，重连失败，请稍后再试")
	errSearch           = errs.New("EXA_SEARCH_FAILED", http.StatusBadGateway, codes.Unavailable, "Exa 搜索失败，请检查服务连接")
	errRateLimit        = errs.New("EXA_RATE_LIMITED", http.StatusTooManyRequests, codes.ResourceExhausted, "Exa 免密钥额度受限，稍后再试或配置 API Key")
	errDirect           = errs.New("EXA_DIRECT_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "Exa 免密钥访问需要直连，请把 mcp.exa.ai 加入出网例外列表，或配置 API Key")
)
