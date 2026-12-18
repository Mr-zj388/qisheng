package tools_test

import (
	"io"
	"strings"
	"testing"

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
