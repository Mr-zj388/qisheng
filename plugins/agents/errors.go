package agents

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errUserRequired     = errs.New("UNAUTHORIZED", http.StatusUnauthorized, codes.Unauthenticated, "智能体设置需要用户登录")
	errRouteNotFound    = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的智能体接口或前端资源")
	errMethodNotAllowed = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "智能体接口不支持此请求方法")
	errInvalidJSON      = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "无法解析智能体设置请求")
	errRequestTooLarge  = errs.New("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, codes.ResourceExhausted, "智能体设置请求过大")
	errPromptRequired   = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请提供系统提示词字段")
)
