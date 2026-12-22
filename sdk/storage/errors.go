package storage

import (
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ErrTooLarge 表示文件内容超过调用方指定的字节上限。
var ErrTooLarge = errors.New("文件超过读取上限")

var (
	errMissingTarget = errors.New("转授需要父句柄和读方插件 ID")
	errInvalidTTL    = errors.New("句柄有效期必须为零或至少一毫秒")
)

// 远端错误的消息、详情和错误链都可能回显句柄，只保留状态码与本地固定文案。
type operationError struct {
	code    codes.Code
	message string
}

func redact(err error, message string) error {
	return operationError{status.Code(err), message}
}

func (e operationError) Error() string { return e.message }

func (e operationError) GRPCStatus() *status.Status { return status.New(e.code, e.message) }
