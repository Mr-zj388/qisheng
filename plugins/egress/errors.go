package egress

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errUserRequired            = errs.New("UNAUTHORIZED", http.StatusUnauthorized, codes.Unauthenticated, "网络设置需要用户登录")
	errInvalidMode             = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请选择跟随系统、手动代理或直连")
	errInvalidProxy            = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请输入带端口的 http、https 或 socks5 代理地址，并在单独字段填写凭据")
	errInvalidCredentials      = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "保存代理密码需要填写用户名。SOCKS5 凭据各最多 255 字节")
	errInvalidTarget           = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请输入不含登录凭据的完整 HTTP 或 HTTPS 网址")
	errInvalidEnvironmentProxy = errs.New("INVALID_ENVIRONMENT_PROXY", http.StatusBadGateway, codes.FailedPrecondition, "环境变量中的代理地址无效")
	errInvalidJSON             = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "无法解析网络设置请求")
	errRequestTooLarge         = errs.New("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, codes.ResourceExhausted, "网络设置请求过大")
	errRouteNotFound           = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的网络接口或前端资源")
	errMethodNotAllowed        = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "网络接口不支持此请求方法")
)
