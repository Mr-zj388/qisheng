package storage

import "errors"

// ErrTooLarge 表示文件内容超过调用方指定的字节上限。
var ErrTooLarge = errors.New("文件超过读取上限")

// DelegateError 仅保留 WithDelegateCode 提取的非零转授失败状态码。
type DelegateError uint32

// Error 返回固定文案，不携带底层消息、详情或错误链。
func (DelegateError) Error() string { return errDelegate.Error() }

// 传输和存储错误可能回显句柄，不能直接写入日志或包装后交给调用方。
var (
	errRead          = errors.New("读取只读文件失败")
	errStore         = errors.New("保存只读文件失败")
	errIssue         = errors.New("签发只读文件句柄失败")
	errDelegate      = errors.New("转授只读文件句柄失败")
	errMissingTarget = errors.New("转授需要父句柄和读方插件 ID")
	errInvalidTTL    = errors.New("句柄有效期必须为零或至少一毫秒")
)
