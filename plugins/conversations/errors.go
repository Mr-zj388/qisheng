package conversations

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errForbidden           = errs.New("FORBIDDEN", http.StatusForbidden, codes.PermissionDenied, "只有用户可以访问会话")
	errNotFound            = errs.New("CONVERSATION_NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到会话")
	errMethodNotAllowed    = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "请求方法不受支持")
	errInvalidJSON         = errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "请求须包含有效的 JSON")
	errInvalidQuestion     = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请输入内容后再发送")
	errInvalidTitle        = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请输入 1 到 30 个字的单行会话标题")
	errInvalidThinking     = errs.New("MODEL_INVALID_REQUEST", http.StatusUnprocessableEntity, codes.InvalidArgument, "当前模型不支持所选思考档位，请重新选择")
	errInvalidPagination   = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "会话列表的游标或每页数量无效")
	errInvalidEventCursor  = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "会话事件的续传游标无效")
	errStorage             = errs.New("CONVERSATION_STORAGE_FAILED", http.StatusInternalServerError, codes.Internal, "无法保存会话，请检查存储空间和数据目录。")
	errRecoveryFailed      = errs.New("CONVERSATION_RECOVERY_FAILED", http.StatusServiceUnavailable, codes.Unavailable, "会话恢复失败，请检查会话日志的写入权限和存储空间，再重启应用。")
	errRunTimeout          = errs.New("CONVERSATION_RUN_TIMEOUT", http.StatusGatewayTimeout, codes.DeadlineExceeded, "本次运行已超过时长上限。")
	errRunActive           = errs.New("CONVERSATION_RUN_ACTIVE", http.StatusConflict, codes.AlreadyExists, "会话正在生成回答")
	errRunNotActive        = errs.New("CONVERSATION_RUN_NOT_ACTIVE", http.StatusConflict, codes.FailedPrecondition, "这次运行已经结束或不在当前会话中")
	errCannotContinue      = errs.New("CONVERSATION_CANNOT_CONTINUE", http.StatusConflict, codes.FailedPrecondition, "只有已停止或已中断的回答可以继续")
	errBranchNotFound      = errs.New("CONVERSATION_BRANCH_NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到要查看的分支")
	errBranchItemNotFound  = errs.New("CONVERSATION_ITEM_NOT_FOUND", http.StatusNotFound, codes.NotFound, "在当前分支中找不到可操作的提问、回答或已停止或中断的运行")
	errBranchDamaged       = errs.New("CONVERSATION_BRANCH_DAMAGED", http.StatusServiceUnavailable, codes.Unavailable, "当前分支的会话日志损坏，无法恢复完整上下文。")
	errInvalidRegenerate   = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请指定一个回答条目或运行")
	errViewChanged         = errs.New("CONVERSATION_VIEW_CHANGED", http.StatusConflict, codes.FailedPrecondition, "会话的分支或模型已切换，请确认当前视图后重试")
	errInvalidModel        = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请选择一个模型")
	errUnavailableModel    = errs.New("MODEL_NOT_FOUND", http.StatusNotFound, codes.NotFound, "所选模型不可用，请改选其他模型")
	errAttachmentNotFound  = errs.New("ATTACHMENT_NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到附件或附件已过期")
	errAttachmentTooLarge  = errs.New("ATTACHMENT_TOO_LARGE", http.StatusRequestEntityTooLarge, codes.InvalidArgument, "单张图片大小不能超过 20 MiB")
	errInvalidAttachment   = errs.New("ATTACHMENT_INVALID", http.StatusUnprocessableEntity, codes.InvalidArgument, "仅支持有效的 PNG、JPEG、WebP 或 GIF 图片")
	errTooManyAttachments  = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "单条消息最多附带 10 张图片")
	errAttachmentCommitted = errs.New("ATTACHMENT_COMMITTED", http.StatusConflict, codes.FailedPrecondition, "已发送的附件无法删除")
	errVisionUnsupported   = errs.New("MODEL_VISION_UNSUPPORTED", http.StatusUnprocessableEntity, codes.FailedPrecondition, "当前模型不支持看图，请移除图片或切换模型")
)

var (
	errProjectPickerForbidden   = errs.New("DESKTOP_CLIENT_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "请在浏览器中输入项目目录的绝对路径")
	errProjectPickerUnavailable = errs.New("DIRECTORY_PICKER_UNAVAILABLE", http.StatusServiceUnavailable, codes.Unavailable, "文件夹选择框暂不可用，请输入项目目录的绝对路径")
)
