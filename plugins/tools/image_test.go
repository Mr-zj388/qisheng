package tools_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/Mr-zj388/qisheng/sdk/filestore"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/Mr-zj388/qisheng/sdk/storage"
)

func TestImageResult(t *testing.T) {
	p := mcp(external("camera"))
	var handle string
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Image{Image: &toolsv1.ToolImage{AttachmentId: "photo", Handle: handle, MediaType: "image/png"}}})
	}
	client := start(t, t.TempDir(), p)
	ctx := t.Context()
	handle = issueImage(t, p)
	response, err := client.CallTool(ctx, &toolsv1.CallToolRequest{Call: call("mcp__my_server__camera")})
	if err != nil || len(response.GetImages()) != 1 || len(response.GetResult().GetContent()) != 1 || response.GetResult().GetContent()[0].GetImage().GetAttachmentId() != "photo" {
		t.Fatalf("图片结果或附件引用有误：%v", err)
	}
	reader, err := client.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	c := storage.NewClient(storagev1.NewStorageServiceClient(reader), client.Logger())
	data, err := c.ReadBytes(ctx, response.GetImages()[0].GetHandle(), int64(len("图片内容")))
	if err != nil || string(data) != "图片内容" {
		t.Fatalf("直接调用方无法通过转授句柄读取图片：%v", err)
	}
}

func issueImage(t *testing.T, p *provider) string {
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
	scope := storage.NewClient(owner, p.Logger()).NewScope()
	t.Cleanup(scope.RevokeAll)
	grant, err := scope.Issue(ctx, hash, "tools", 0)
	if err != nil {
		t.Fatal(err)
	}
	return grant.Handle
}

func TestFailedImages(t *testing.T) {
	for _, tc := range []struct {
		name string
		want codes.Code
	}{
		{"第二张转授失败", codes.PermissionDenied},
		{"结果流异常", codes.Aborted},
		{"编码错误回显句柄", codes.Unknown},
		{"调用取消", codes.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := web()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var handle string
			p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, execution *toolsv1.Execution) error {
				first := &toolsv1.ToolImage{AttachmentId: "a", Handle: handle, MediaType: "image/png"}
				if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Image{Image: first}}); err != nil {
					return err
				}
				if execution.GetCallId() == "retry" {
					return nil
				}
				if tc.want == codes.PermissionDenied {
					second := &toolsv1.ToolImage{AttachmentId: "b", Handle: "invalid", MediaType: "image/png"}
					return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Image{Image: second}})
				}
				// 收到复核确认时，tools 已收到图片，取消不会抢在图片到达前。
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
				if tc.want == codes.Unknown {
					return status.Errorf(codes.Unknown, "invalid UTF-8 %s", handle)
				}
				return status.Errorf(codes.Aborted, "提供方中断 %s", handle)
			}
			client := start(t, t.TempDir(), p)
			handle = issueImage(t, p)
			req := &toolsv1.CallToolRequest{Call: fetch(secretURL), Context: &toolsv1.ApprovalContext{KnownUrls: []string{secretURL}}}
			result, err := client.CallTool(ctx, req)
			if err != nil && strings.Contains(err.Error(), handle) {
				t.Fatal("工具错误泄露入站图片句柄")
			}
			if status.Code(err) != tc.want || len(result.GetImages()) != 0 {
				t.Fatalf("期待 %s，实际 %v", tc.want, err)
			}
			// 调用方取消可能先于服务端回收完成，使用独立上下文重试。同步失败必须立即失效。
			retryCtx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			retry := &toolsv1.CallToolRequest{Call: fetch(secretURL), Context: req.GetContext()}
			retry.Call.CallId = "retry"
			for {
				_, err := client.CallTool(retryCtx, retry)
				if status.Code(err) == codes.PermissionDenied {
					break
				}
				if tc.want != codes.Canceled || err != nil {
					t.Fatalf("失败后首张图片仍可转授：%v", err)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestCallToolDropsImageErrorDetails(t *testing.T) {
	p := mcp(external("camera"))
	var first, second string
	var log bytes.Buffer
	// 等待内核和辅助进程停止后再检查完整日志。
	t.Cleanup(func() {
		if first != "" && strings.Contains(log.String(), first) || second != "" && strings.Contains(log.String(), second) {
			t.Error("工具日志包含图片句柄")
		}
	})
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		for i, handle := range []string{first, second} {
			image := &toolsv1.ToolImage{AttachmentId: fmt.Sprintf("photo-%d", i), Handle: handle, MediaType: "image/png"}
			if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Image{Image: image}}); err != nil {
				return err
			}
		}
		st, err := status.New(codes.Aborted, "提供方中断").WithDetails(&errdetails.ErrorInfo{
			Reason: "ABORTED", Metadata: map[string]string{"first": first, "second": second},
		})
		if err != nil {
			return err
		}
		return fmt.Errorf("调用失败: %w", st.Err())
	}
	client := &observer{}
	opts := plugintest.Options{
		CriticalPluginIDs: []string{"storage", "tools", "server", "mcp"},
		Logger:            slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if err := plugintest.Start(t, opts, p, plugintest.NewStorage(t.TempDir()), plugintest.WithHelper("tools", nil), client); err != nil {
		t.Fatal(err)
	}
	first, second = issueImage(t, p), issueImage(t, p)
	_, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call("mcp__my_server__camera")})
	if status.Code(err) != codes.Aborted {
		t.Fatalf("调用应保留 Aborted，得到 %s", status.Code(err))
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		st, _ := status.FromError(e)
		if len(st.Details()) != 0 {
			t.Error("CallTool 不应保留提供方的 gRPC 详情")
		}
		for _, handle := range []string{first, second} {
			if strings.Contains(e.Error(), handle) || strings.Contains(st.Message(), handle) {
				t.Error("CallTool 错误链包含图片句柄")
			}
		}
	}
}

func TestCancelDuringSpillFinishRevokesImage(t *testing.T) {
	p := mcp(external("camera"))
	var image string
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: strings.Repeat("中", 12001)}}); err != nil {
			return err
		}
		return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Image{Image: &toolsv1.ToolImage{AttachmentId: "photo", Handle: image, MediaType: "image/png"}}})
	}
	client := &observer{}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "tools", "server", "mcp"}}
	if err := plugintest.Start(t, opts, p, plugintest.NewStorage(t.TempDir()), plugintest.WithHelper("cancel-on-spill", nil), client); err != nil {
		t.Fatal(err)
	}
	image = issueImage(t, p)
	// 仅取消插件内的执行上下文，保持外层 RPC 存活直到回收完成。
	req := &toolsv1.CallToolRequest{Call: call("mcp__my_server__camera")}
	_, err := client.CallTool(t.Context(), req)
	if status.Code(err) != codes.Canceled {
		t.Errorf("应在全文收尾期间取消调用，得到 %v", err)
	}
	if _, err := client.CallTool(t.Context(), req); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("全文收尾取消后图片仍可转授：%v", err)
	}
}
