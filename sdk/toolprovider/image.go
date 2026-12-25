// Package toolprovider 提供工具执行流的图片交接能力。
package toolprovider

import (
	"github.com/Mr-zj388/qisheng/sdk"
	tv "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Image 引用提供方已保存的文件。Hash 为内容哈希，AttachmentID 标识本次返回的图片。
type Image struct {
	Hash         string
	AttachmentID string
	MediaType    string
}

// SendImage 逐张签发并交接图片，调用期间独占执行流的读写。
// 发送成功只代表消息进入传输层，收到 tools 的登记回执后才能移交回收责任。
func SendImage(stream tv.ToolProvider_ExecuteToolServer, start *tv.Execution, blobs *storage.Client, image Image) error {
	ctx := stream.Context()
	if sdk.CallerID(ctx) != "tools" {
		return status.Error(codes.PermissionDenied, "请通过工具服务调用")
	}
	if !start.GetSupportsImageReceipts() {
		return status.Error(codes.FailedPrecondition, "工具服务不支持图片接收确认")
	}
	if image.AttachmentID == "" {
		return status.Error(codes.InvalidArgument, "图片缺少附件 ID")
	}
	scope := blobs.NewScope()
	defer scope.RevokeAll()
	grant, err := scope.Issue(ctx, image.Hash, "tools", 0)
	if err != nil {
		return err
	}
	frame := &tv.ToolImage{Handle: grant.Handle, AttachmentId: image.AttachmentID, MediaType: image.MediaType}
	if err := stream.Send(&tv.ExecuteToolResponse{Frame: &tv.ExecuteToolResponse_Image{Image: frame}, RequireImageReceipt: true}); err != nil {
		return err
	}
	ack, err := stream.Recv()
	if err != nil {
		return err
	}
	if ack.GetImageReceived() != image.AttachmentID {
		return status.Error(codes.InvalidArgument, "图片接收确认与附件不符")
	}
	scope.Disarm()
	return nil
}
