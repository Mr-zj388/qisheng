package system

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	routeNotFound       = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的系统接口或前端资源")
	methodNotAllowed    = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "路由不支持此请求方法")
	invalidEventCursor  = errs.New("PLUGIN_EVENT_CURSOR_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "插件状态游标无效，请重新读取插件列表")
	controlUserRequired = errs.New("PLUGIN_CONTROL_USER_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "插件控制需要经 server 认证的有效用户请求")
	pluginNotFound      = errs.New("PLUGIN_NOT_FOUND", http.StatusNotFound, codes.NotFound, "当前组合中没有该插件")
)
