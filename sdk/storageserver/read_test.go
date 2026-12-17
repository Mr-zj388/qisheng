package storageserver

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk/filestore"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type countingStream struct {
	grpc.ServerStream
	ctx      context.Context
	received int64
}

func (s *countingStream) Context() context.Context { return s.ctx }

func (s *countingStream) Send(frame *storagev1.ReadBlobResponse) error {
	s.received += int64(len(frame.GetData()))
	return nil
}

func TestReadBlobChecksCumulativeSize(t *testing.T) {
	f := setupQuota(t)
	owner := caller(t.Context(), "notes")
	paths, err := f.GetPaths(owner, &storagev1.GetPathsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := filestore.Open(paths.GetFilesDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	content := make([]byte, 300_000)
	hash, err := store.Put(bytes.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	// 首帧始终合法。第二帧可能使累计值越界，也可能在读完后仍短于签发长度。
	for _, size := range []int64{270_000, 300_001} {
		if err := os.Truncate(filepath.Join(paths.GetFilesDir(), hash[:2], hash), size); err != nil {
			t.Fatal(err)
		}
		issued, err := f.IssueBlobHandle(owner, &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "reader"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Put(bytes.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		stream := &countingStream{ctx: caller(t.Context(), "reader")}
		err = f.ReadBlob(&storagev1.ReadBlobRequest{Handle: issued.GetHandle()}, stream)
		if status.Code(err) != codes.DataLoss || stream.received == 0 || stream.received > size {
			t.Errorf("声明 %d 字节，已发 %d 字节，结束状态 %v，期望 DataLoss 且不超额", size, stream.received, err)
		}
	}
}
