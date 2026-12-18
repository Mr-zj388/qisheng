package modelcontext

// InputError 表示本地组装模型请求时发现的输入问题，不能通过重试恢复。
type InputError struct {
	Code    string
	Message string
}

func (e *InputError) Error() string { return e.Message }

// InvalidAttachment 不向用户泄露句柄、文件路径或存储内部错误。
var InvalidAttachment = &InputError{"MODEL_ATTACHMENT_INVALID", "图片附件无效或已失效，请重新上传"}

// ImageBudget 按实际发送次数累计看图副本的原始字节，重复引用也占请求体积。
type ImageBudget int64

// Add 在转授或读取之前检查每个引用，避免先分配过大的缓冲区。
func (total *ImageBudget) Add(size int64, mime string) *InputError {
	if size > 4<<20 {
		return &InputError{"MODEL_IMAGE_TOO_LARGE", "单张看图副本不能超过 4 MiB"}
	}
	if size <= 0 || (mime != "image/png" && mime != "image/jpeg" && mime != "image/webp") {
		return InvalidAttachment
	}
	*total += ImageBudget(size)
	if *total > 20<<20 {
		return &InputError{"MODEL_IMAGES_TOTAL_TOO_LARGE", "本次请求的图片合计不能超过 20 MiB"}
	}
	return nil
}
