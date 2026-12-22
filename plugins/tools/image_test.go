package tools_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Mr-zj388/qisheng/sdk/filestore"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
)

func TestImageResult(t *testing.T) {
	p := mcp(external("camera"))
	var handle string
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Image{Image: &toolsv1.ToolImage{AttachmentId: "photo", Handle: handle, MediaType: "image/png"}}})
	}
	client := start(t, t.TempDir(), p)
	ctx := t.Context()
	owner, hash := imageOwner(t, p)
	issued, err := owner.IssueBlobHandle(ctx, &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "tools"})
	if err != nil {
		t.Fatal(err)
	}
	handle = issued.GetHandle()
	response, err := client.CallTool(ctx, &toolsv1.CallToolRequest{Call: call("mcp__my_server__camera")})
	if err != nil || len(response.GetImages()) != 1 || len(response.GetResult().GetContent()) != 1 || response.GetResult().GetContent()[0].GetImage().GetAttachmentId() != "photo" {
		t.Fatal(response, err)
	}
	reader, err := client.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := storagev1.NewStorageServiceClient(reader).ReadBlob(ctx, &storagev1.ReadBlobRequest{Handle: response.GetImages()[0].GetHandle()})
	if err != nil {
		t.Fatal(err)
	}
	first, err := stream.Recv()
	if err != nil || string(first.GetData()) != "图片内容" {
		t.Fatal(first, err)
	}
	if _, err := stream.Recv(); err != io.EOF {
		t.Fatal(err)
	}
}

func imageOwner(t *testing.T, p *provider) (storagev1.StorageServiceClient, string) {
	t.Helper()
	ctx := t.Context()
	conn, err := p.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	owner := storagev1.NewStorageServiceClient(conn)
	paths, err := owner.GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	files, err := filestore.Open(paths.GetFilesDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	hash, err := files.Put(strings.NewReader("图片内容"))
	if err != nil {
		t.Fatal(err)
	}
	return owner, hash
}

func TestFailedImagesReturnQuota(t *testing.T) {
	const ownerLimit = 1024
	for _, tc := range []struct {
		name string
		want codes.Code
	}{
		{"第二张转授失败", codes.ResourceExhausted},
		{"结果流异常", codes.Aborted},
		{"调用取消", codes.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := web()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var images []*toolsv1.ToolImage
			p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
				for _, image := range images {
					if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Image{Image: image}}); err != nil {
						return err
					}
				}
				if tc.want == codes.ResourceExhausted {
					return nil
				}
				// 收到复核确认时，tools 已收齐前面两帧，取消不会抢在图片到达前。
				if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Destination{Destination: secretURL}}); err != nil {
					return err
				}
				if _, err := stream.Recv(); err != nil {
					return err
				}
				if tc.want == codes.Canceled {
					cancel()
					<-stream.Context().Done()
					return stream.Context().Err()
				}
				return status.Error(codes.Aborted, "提供方中断")
			}
			client := start(t, t.TempDir(), p)
			owner, hash := imageOwner(t, p)
			issue := func() (*storagev1.IssueBlobHandleResponse, error) {
				return owner.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "tools"})
			}
			// 仅余一个可转授名额。第一张能成功，第二张恰好耗尽额度。
			for i := 0; i < ownerLimit-1; i++ {
				grant, err := issue()
				if err != nil {
					t.Fatal(err)
				}
				if i < 2 {
					images = append(images, &toolsv1.ToolImage{AttachmentId: []string{"a", "b"}[i], Handle: grant.GetHandle(), MediaType: "image/png"})
				}
			}
			_, err := client.CallTool(ctx, &toolsv1.CallToolRequest{Call: fetch(secretURL), Context: &toolsv1.ApprovalContext{KnownUrls: []string{secretURL}}})
			if status.Code(err) != tc.want {
				t.Fatalf("期待 %s，实际 %v", tc.want, err)
			}
			// 两个入站授权及可能产生的子句柄均须失效。取消时客户端可先于服务端清理返回。
			deadline := time.Now().Add(3 * time.Second)
			for i := 0; i < 3; i++ {
				_, err := issue()
				for tc.want == codes.Canceled && status.Code(err) == codes.ResourceExhausted && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
					_, err = issue()
				}
				if err != nil {
					t.Fatalf("失败后仅恢复 %d/3 个名额：%v", i, err)
				}
			}
		})
	}
}

func TestCancelDuringSpillFinishReturnsImageQuota(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := web()
	var image string
	text := strings.Repeat("中", 12001)
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		for _, frame := range []*toolsv1.ExecuteToolResponse{
			{Frame: &toolsv1.ExecuteToolResponse_Text{Text: text}},
			{Frame: &toolsv1.ExecuteToolResponse_Image{Image: &toolsv1.ToolImage{AttachmentId: "photo", Handle: image, MediaType: "image/png"}}},
			{Frame: &toolsv1.ExecuteToolResponse_Destination{Destination: secretURL}},
		} {
			if err := stream.Send(frame); err != nil {
				return err
			}
		}
		// 等 tools 已经收齐全部结果，再让流结束，转授图片并进入全文收尾。
		if _, err := stream.Recv(); err != nil {
			return err
		}
		time.AfterFunc(50*time.Millisecond, cancel)
		return nil
	}
	client := start(t, dir, p)
	owner, hash := imageOwner(t, p)
	req := &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "tools"}
	grant, err := owner.IssueBlobHandle(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	image = grant.GetHandle()

	// 同名损坏文件让 Put 在发布前校验旧内容。只有进入 finish 才会修复，
	// 因此文件被替换还能排除取消过早、根本没转授图片的误通过。
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
	path := filepath.Join(dir, "plugins", "tools", "files", key[:2], key)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 256<<20); err != nil {
		t.Fatal(err)
	}
	_, err = client.CallTool(ctx, &toolsv1.CallToolRequest{
		Call:    fetch(secretURL),
		Context: &toolsv1.ApprovalContext{KnownUrls: []string{secretURL}},
	})
	if status.Code(err) != codes.Canceled {
		t.Fatalf("应在全文收尾期间取消调用，得到 %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		info, err := os.Stat(path)
		if err == nil && info.Size() == int64(len(text)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("全文未完成发布，未命中收尾期间的取消：%v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 0; i < 1024; i++ {
		if _, err := owner.IssueBlobHandle(t.Context(), req); err != nil {
			t.Fatalf("取消后仅恢复 %d/1024 个名额：%v", i, err)
		}
	}
}
