package storageserver

import (
	"errors"
	"io/fs"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	"google.golang.org/grpc/codes"
)

var (
	errCallerRequired    = errs.New("STORAGE_CALLER_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "存储服务需要插件调用方身份")
	errHandleDenied      = errs.New("STORAGE_HANDLE_DENIED", http.StatusForbidden, codes.PermissionDenied, "只读文件句柄无效或未获授权")
	errHandleLimit       = errs.New("STORAGE_HANDLE_LIMIT", http.StatusTooManyRequests, codes.ResourceExhausted, "只读文件句柄数量已达上限")
	errInvalidTTL        = errs.New("STORAGE_INVALID_TTL", http.StatusUnprocessableEntity, codes.InvalidArgument, "句柄有效期不能为负数或超过 1 小时")
	errPluginUnavailable = errs.New("STORAGE_PLUGIN_UNAVAILABLE", http.StatusConflict, codes.FailedPrecondition, "拥有方或读方插件未运行")
	errReaderRequired    = errs.New("STORAGE_READER_REQUIRED", http.StatusUnprocessableEntity, codes.InvalidArgument, "读方插件 ID 不能为空")
	errInvalidDelegation = errs.New("STORAGE_INVALID_DELEGATION", http.StatusConflict, codes.FailedPrecondition, "句柄转授不能形成环或超过 8 次")
)

func blobError(err error) error {
	switch {
	case errors.Is(err, filestore.ErrInvalidHash):
		return errs.New("STORAGE_INVALID_HASH", http.StatusUnprocessableEntity, codes.InvalidArgument, "无效的文件哈希")
	case errors.Is(err, fs.ErrNotExist):
		return errs.New("STORAGE_BLOB_NOT_FOUND", http.StatusNotFound, codes.NotFound, "文件不存在")
	case errors.Is(err, fs.ErrPermission):
		return errs.New("STORAGE_BLOB_DENIED", http.StatusForbidden, codes.PermissionDenied, "不能访问该文件")
	case errors.Is(err, filestore.ErrCorrupt):
		return errs.New("STORAGE_BLOB_CORRUPT", http.StatusInternalServerError, codes.DataLoss, "文件长度或哈希与句柄记录不符")
	default:
		return err
	}
}
