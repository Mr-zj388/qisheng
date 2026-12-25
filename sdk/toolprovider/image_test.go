package toolprovider_test

import (
	"context"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	tv "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"github.com/Mr-zj388/qisheng/sdk/toolprovider"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type fakeStorage struct {
	storagev1.StorageServiceClient
	issued  int
	revoked []string
}

func (f *fakeStorage) IssueBlobHandle(_ context.Context, _ *storagev1.IssueBlobHandleRequest, _ ...grpc.CallOption) (*storagev1.IssueBlobHandleResponse, error) {
	f.issued++
	return &storagev1.IssueBlobHandleResponse{Handle: "handle-1"}, nil
}

func (f *fakeStorage) RevokeBlobHandle(_ context.Context, req *storagev1.RevokeBlobHandleRequest, _ ...grpc.CallOption) (*storagev1.RevokeBlobHandleResponse, error) {
	f.revoked = append(f.revoked, req.GetHandle())
	return &storagev1.RevokeBlobHandleResponse{}, nil
}

type fakeStream struct {
	tv.ToolProvider_ExecuteToolServer
	ctx  context.Context
	sent []*tv.ExecuteToolResponse
	ack  *tv.ExecuteToolRequest
}

func (s *fakeStream) Context() context.Context { return s.ctx }

func (s *fakeStream) Send(res *tv.ExecuteToolResponse) error {
	s.sent = append(s.sent, res)
	return nil
}

func (s *fakeStream) Recv() (*tv.ExecuteToolRequest, error) {
	return s.ack, nil
}

func callerCtx(callerID string) context.Context {
	if callerID == "" {
		return context.Background()
	}
	return metadata.NewIncomingContext(context.Background(), metadata.Pairs(sdk.IdentityCallerIDKey, callerID))
}

func TestSendImage(t *testing.T) {
	img := toolprovider.Image{Hash: "sha256:abc", AttachmentID: "att-1", MediaType: "image/png"}

	t.Run("调用方非 tools 被拒绝", func(t *testing.T) {
		store := &fakeStorage{}
		stream := &fakeStream{ctx: callerCtx("conversations")}
		err := toolprovider.SendImage(stream, &tv.Execution{SupportsImageReceipts: true}, storage.NewClient(store, nil), img)
		if status.Code(err) != codes.PermissionDenied {
			t.Fatalf("期待 PermissionDenied，实际 %v", err)
		}
		if store.issued != 0 || len(stream.sent) != 0 {
			t.Fatalf("拒绝非 tools 调用前不应签发句柄或发送帧: issued=%d sent=%d", store.issued, len(stream.sent))
		}
	})

	t.Run("对端不支持图片回执被拒绝", func(t *testing.T) {
		store := &fakeStorage{}
		stream := &fakeStream{ctx: callerCtx("tools")}
		err := toolprovider.SendImage(stream, &tv.Execution{SupportsImageReceipts: false}, storage.NewClient(store, nil), img)
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("期待 FailedPrecondition，实际 %v", err)
		}
		if store.issued != 0 || len(stream.sent) != 0 {
			t.Fatalf("对端不支持回执时不应签发句柄或发送帧: issued=%d sent=%d", store.issued, len(stream.sent))
		}
	})

	t.Run("回执附件 ID 不匹配时返回错误并回收句柄", func(t *testing.T) {
		store := &fakeStorage{}
		stream := &fakeStream{
			ctx: callerCtx("tools"),
			ack: &tv.ExecuteToolRequest{Frame: &tv.ExecuteToolRequest_ImageReceived{ImageReceived: "other-att"}},
		}
		err := toolprovider.SendImage(stream, &tv.Execution{SupportsImageReceipts: true}, storage.NewClient(store, nil), img)
		if status.Code(err) != codes.InvalidArgument {
			t.Fatalf("期待 InvalidArgument，实际 %v", err)
		}
		if store.issued != 1 || len(store.revoked) != 1 || store.revoked[0] != "handle-1" {
			t.Fatalf("回执不匹配时必须回收已签发句柄: issued=%d revoked=%v", store.issued, store.revoked)
		}
	})

	t.Run("回执匹配时交接句柄且不回收", func(t *testing.T) {
		store := &fakeStorage{}
		stream := &fakeStream{
			ctx: callerCtx("tools"),
			ack: &tv.ExecuteToolRequest{Frame: &tv.ExecuteToolRequest_ImageReceived{ImageReceived: "att-1"}},
		}
		err := toolprovider.SendImage(stream, &tv.Execution{SupportsImageReceipts: true}, storage.NewClient(store, nil), img)
		if err != nil {
			t.Fatalf("正常交接不应失败: %v", err)
		}
		if store.issued != 1 || len(store.revoked) != 0 || len(stream.sent) != 1 || !stream.sent[0].GetRequireImageReceipt() {
			t.Fatalf("正常交接状态异常: issued=%d revoked=%v sent=%v", store.issued, store.revoked, stream.sent)
		}
	})
}
