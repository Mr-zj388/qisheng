package conversations

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errForbidden         = errs.New("FORBIDDEN", http.StatusForbidden, codes.PermissionDenied, "只有用户可以访问会话")
	errNotFound          = errs.New("CONVERSATION_NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到会话")
	errMethodNotAllowed  = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "请求方法不受支持")
	errInvalidJSON       = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "请求须包含有效的提问 JSON")
	errInvalidQuestion   = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请输入内容后再发送")
	errInvalidPagination = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "会话列表的游标或每页数量无效")
	errStorage           = errs.New("CONVERSATION_STORAGE_FAILED", http.StatusInternalServerError, codes.Internal, "无法保存会话，请检查存储空间和数据目录。")
	errRunTimeout        = errs.New("CONVERSATION_RUN_TIMEOUT", http.StatusGatewayTimeout, codes.DeadlineExceeded, "本次运行已超过时长上限。")
	errRunActive         = errs.New("CONVERSATION_RUN_ACTIVE", http.StatusConflict, codes.AlreadyExists, "会话正在生成回答")
)
