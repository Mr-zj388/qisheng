package storage_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, nil)
}

type caller struct {
	id string
	storagev1.StorageServiceClient
}

func (p *caller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:           p.id,
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
	}
}

func (p *caller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.StorageServiceClient = storagev1.NewStorageServiceClient(conn)
	return nil
}

type fixture struct {
	owner, reader, leaf *caller
	dir, hash           string
}

func setup(t *testing.T, data []byte) fixture {
	t.Helper()
	f := fixture{owner: &caller{id: "owner"}, reader: &caller{id: "reader"}, leaf: &caller{id: "leaf"}}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "owner", "reader", "leaf"}}
	// 内置工厂用 plugintest.NewStorage 启动真实存储，覆盖两种插件运行方式。
	if err := plugintest.Start(t, opts, plugintest.WithHelper("plugintest/storage", t.TempDir()), f.owner, f.reader, f.leaf); err != nil {
		t.Fatal(err)
	}
	paths, err := f.owner.GetPaths(t.Context(), &storagev1.GetPathsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	f.dir = paths.GetFilesDir()
	store, err := filestore.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	f.hash, err = store.Put(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) issue(t *testing.T) string {
	t.Helper()
	grant, err := f.owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: f.hash, ReaderPluginId: f.reader.id})
	if err != nil {
		t.Fatal(err)
	}
	return grant.GetHandle()
}

func TestReadCompleteBlob(t *testing.T) {
	for _, data := range [][]byte{nil, bytes.Repeat([]byte("跨帧附件"), 30000)} {
		f := setup(t, data)
		c := storage.NewClient(f.reader, slog.Default())
		handle := f.issue(t)
		got, err := c.ReadBytes(t.Context(), handle, int64(len(data)))
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("完整读取 %d 字节，得到 %d 字节，错误 %v", len(data), len(got), err)
		}
		dst, err := filestore.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		hash, size, err := c.ReadToStore(t.Context(), handle, dst, int64(len(data)))
		if err != nil || hash != f.hash || size != int64(len(data)) || dst.Verify(hash) != nil {
			t.Fatalf("保存完整内容得到 %s，%d 字节，错误 %v", hash, size, err)
		}
		_ = dst.Close()
	}
}

func TestReadDiscardsCorruptBlob(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 300000)
	f := setup(t, data)
	handle := f.issue(t)
	// 等长篡改，所有帧均已送达，直到流末哈希校验才报 DATA_LOSS。
	data[len(data)-1] = 'b'
	if err := os.WriteFile(filepath.Join(f.dir, f.hash[:2], f.hash), data, 0o600); err != nil {
		t.Fatal(err)
	}
	assertReadFailed(t, f.reader, handle, int64(len(data)), status.Error(codes.DataLoss, ""))
}

func TestReadExceedsLimit(t *testing.T) {
	f := setup(t, make([]byte, 300000))
	handle := f.issue(t)
	// 第一帧在限额内，第二帧超过上限一个字节。
	for _, limit := range []int64{299999, 0, -1} {
		assertReadFailed(t, f.reader, handle, limit, storage.ErrTooLarge)
	}
}

func assertReadFailed(t *testing.T, rpc storagev1.StorageServiceClient, handle string, limit int64, want error, other ...string) {
	t.Helper()
	handles := append(other, handle)
	var log bytes.Buffer
	c := storage.NewClient(rpc, slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	check := func(err error) {
		t.Helper()
		if want == storage.ErrTooLarge {
			if !errors.Is(err, storage.ErrTooLarge) {
				t.Errorf("超过限额应返回 ErrTooLarge，实际错误类型 %T", err)
			}
			return
		}
		assertStorageError(t, err, status.Code(want), "读取只读文件失败")
	}
	data, err := c.ReadBytes(t.Context(), handle, limit)
	check(err)
	if data != nil {
		t.Errorf("失败时返回 %d 字节，错误类型 %T", len(data), err)
	}
	dir := t.TempDir()
	store, err := filestore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	hash, size, err := c.ReadToStore(t.Context(), handle, store, limit)
	check(err)
	if hash != "" || size != 0 {
		t.Errorf("失败时返回 %d 字节，错误类型 %T", size, err)
	}
	for _, h := range handles {
		if strings.Contains(log.String(), h) {
			t.Error("读取日志泄露句柄")
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("失败后不应发布文件或遗留临时文件，得到 %v，错误 %v", entries, err)
	}
}

// 在真实传输边界模拟建流失败或首帧之后中断，故意让底层错误回显请求。
type brokenRPC struct {
	storagev1.StorageServiceClient
	failOpen bool
	failure  error
}

func (c brokenRPC) ReadBlob(ctx context.Context, req *storagev1.ReadBlobRequest, opts ...grpc.CallOption) (storagev1.StorageService_ReadBlobClient, error) {
	if c.failOpen {
		return nil, c.failure
	}
	stream, err := c.StorageServiceClient.ReadBlob(ctx, req, opts...)
	if err != nil {
		return nil, err
	}
	return &brokenStream{StorageService_ReadBlobClient: stream, failure: c.failure}, nil
}

type brokenStream struct {
	storagev1.StorageService_ReadBlobClient
	failure error
	sent    bool
}

func (s *brokenStream) Recv() (*storagev1.ReadBlobResponse, error) {
	if s.sent {
		return nil, s.failure
	}
	s.sent = true
	return s.StorageService_ReadBlobClient.Recv()
}

type failedStore struct{ failure error }

func (s failedStore) Put(src io.Reader) (string, error) {
	if _, err := io.Copy(io.Discard, src); err != nil {
		return "", errors.Join(err, s.failure)
	}
	return "", s.failure
}

func TestReadToStoreReturnsLocalError(t *testing.T) {
	f := setup(t, []byte("附件"))
	handle := f.issue(t)
	c := storage.NewClient(f.reader, slog.Default())
	failure := fmt.Errorf("发布附件: %w", os.ErrPermission)
	hash, size, err := c.ReadToStore(t.Context(), handle, failedStore{failure}, 100)
	if err != failure || hash != "" || size != 0 {
		t.Fatalf("本地存储失败应原样返回错误和空结果，实际错误类型 %T", err)
	}
}

func TestReadInterruptedAndRedacted(t *testing.T) {
	f := setup(t, []byte("附件"))
	handle, other := f.issue(t), f.issue(t)
	for name, failure := range sensitiveFailures(t, handle, other) {
		t.Run(name, func(t *testing.T) {
			for _, failOpen := range []bool{true, false} {
				assertReadFailed(t, brokenRPC{f.reader, failOpen, failure}, handle, 100, failure, other)
			}
			var log bytes.Buffer
			// 读流失败时，即使 Put 同时返回其他错误，也不能泄露底层详情。
			c := storage.NewClient(brokenRPC{StorageServiceClient: f.reader, failure: failure}, slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
			_, _, err := c.ReadToStore(t.Context(), handle, failedStore{failure}, 100)
			assertStorageError(t, err, status.Code(failure), "读取只读文件失败")
			if strings.Contains(log.String(), handle) || strings.Contains(log.String(), other) {
				t.Error("存储失败日志泄露句柄")
			}
		})
	}
}
