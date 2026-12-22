package models_test

import (
	"context"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/modeltest"
	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type imageProvider struct {
	modelCaptureProvider
	storage  *storage.Client
	requests chan *modelsv1.ChatRequest
}

func (p *imageProvider) Manifest() *kernelv1.Manifest {
	m := p.modelCaptureProvider.Manifest()
	m.Dependencies = []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}}
	return m
}

func (p *imageProvider) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.storage = storage.NewClient(storagev1.NewStorageServiceClient(conn), host.Logger())
	modelsv1.RegisterProviderServer(host, p)
	return nil
}

func (p *imageProvider) Chat(req *modelsv1.ProviderChatRequest, stream modelsv1.Provider_ChatServer) error {
	p.requests <- req.GetChat()
	switch req.GetChat().GetSystemPrompt() {
	case "失败":
		return status.Error(codes.Unavailable, "中断提供方")
	case "取消":
		<-stream.Context().Done()
		return stream.Context().Err()
	}
	return stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}}}})
}

func startImageChat(t *testing.T, storage sdk.Plugin) (*modeltest.Caller, *imageProvider, *modelsv1.ChatRequest) {
	t.Helper()
	caller := &modeltest.Caller{}
	provider := &imageProvider{requests: make(chan *modelsv1.ChatRequest, 8)}
	options := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "models", "server", "capture"}}
	if err := plugintest.Start(t, options, storage, plugintest.NewSecrets(), plugintest.WithHelper("models", nil), caller, provider); err != nil {
		t.Fatal(err)
	}
	ref := caller.Register(t, "http://127.0.0.1:1")
	caller.SetCapabilities(t, ref, true, true, "{}")
	image := &commonv1.MessageContent{Content: &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: "file"}}}
	msg := &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: []*commonv1.MessageContent{image}}
	req := &modelsv1.ChatRequest{Model: ref, Items: []*commonv1.ConversationItem{{Id: "q", Content: &commonv1.ConversationItem_Message{Message: msg}}}, ImageHandles: map[string]*modelsv1.ImageHandle{"file": caller.Image(t, []byte("附件"))}}
	return caller, provider, req
}

func TestImageDelegationLifetime(t *testing.T) {
	caller, provider, req := startImageChat(t, plugintest.NewStorage(t.TempDir()))
	parent := req.ImageHandles["file"].Handle
	for _, scenario := range []string{"成功", "失败", "取消", "再次成功"} {
		t.Run(scenario, func(t *testing.T) {
			req.SystemPrompt = scenario
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stream, err := caller.Models.Chat(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			var sent *modelsv1.ChatRequest
			select {
			case sent = <-provider.requests:
			case <-time.After(5 * time.Second):
				t.Fatal("没有收到提供方请求")
			}
			child := sent.GetImageHandles()["file"]
			if child.GetHandle() == "" || child.Handle == parent || child.SizeBytes != 6 {
				t.Fatal("未按实际提供方转授子句柄")
			}
			if scenario == "取消" {
				cancel()
			} else {
				resp, err := stream.Recv()
				if err != nil || (resp.GetEvent().GetRunFinished().GetError() != nil) != (scenario == "失败") {
					t.Fatalf("终态异常 %v %v", resp, err)
				}
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				_, err := provider.storage.ReadBytes(t.Context(), child.Handle, child.SizeBytes)
				if status.Code(err) == codes.PermissionDenied {
					break
				}
				if scenario != "取消" || time.Now().After(deadline) {
					t.Fatalf("子句柄应立即失效：%v", err)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if req.ImageHandles["file"].Handle != parent {
				t.Fatal("修改了原请求")
			}
		})
	}
}

func TestImageBudget(t *testing.T) {
	caller, provider, request := startImageChat(t, plugintest.NewStorage(t.TempDir()))
	for _, tc := range []struct {
		name, code string
		size       int64
		count      int
	}{
		{"单张", "MODEL_IMAGE_TOO_LARGE", 4<<20 + 1, 1},
		{"重复引用", "MODEL_IMAGES_TOTAL_TOO_LARGE", 4 << 20, 6},
		{"虚报大小", "MODEL_ATTACHMENT_INVALID", 7, 1},
		{"缺失句柄", "MODEL_ATTACHMENT_INVALID", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := proto.CloneOf(request)
			req.ImageHandles["file"].SizeBytes = tc.size
			if tc.size == 0 {
				req.ImageHandles = nil
			}
			msg := req.Items[0].GetMessage()
			for i := 1; i < tc.count; i++ {
				msg.Content = append(msg.Content, msg.Content[0])
			}
			finish, _ := caller.Chat(t, req)
			if finish.GetError().GetCode() != tc.code || finish.GetError().GetRetryable() || len(provider.requests) != 0 {
				t.Fatalf("预期出网前拒绝 %s，得到 %v", tc.code, finish)
			}
		})
	}
}

func TestHistoryCapabilitiesAndNewQuestion(t *testing.T) {
	caller, provider, req := startImageChat(t, plugintest.NewStorage(t.TempDir()))
	req.Tools = []*modelsv1.ToolDefinition{{Name: "read"}}
	req.ToolChoice = &modelsv1.ToolChoice{Mode: modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED, Name: "read"}
	q := req.Items[0]
	req.Items = []*commonv1.ConversationItem{
		{Content: &commonv1.ConversationItem_ToolCall{ToolCall: &commonv1.ToolCallItem{CallId: "once", Name: "read", RawArguments: "{}"}}},
		{Content: &commonv1.ConversationItem_ToolResult{ToolResult: &commonv1.ToolResultItem{CallId: "once", IsError: true, Content: q.GetMessage().Content}}},
		q,
		{Status: commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE, IncompleteReason: commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT, Content: &commonv1.ConversationItem_ToolCall{ToolCall: &commonv1.ToolCallItem{CallId: "partial", Name: "read", RawArguments: "{"}}},
	}
	saved := proto.CloneOf(req)
	for _, tc := range []struct{ vision, tools bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		caller.SetCapabilities(t, req.Model, tc.vision, tc.tools, "{}")
		if !tc.vision {
			req.ImageHandles = nil
		} else {
			req.ImageHandles = saved.ImageHandles
		}
		finish, _ := caller.Chat(t, req)
		if finish.GetError() != nil {
			t.Fatalf("历史消息不应被拒绝：%v", finish)
		}
		sent := <-provider.requests
		if last := sent.Items[3]; last.GetToolCall() != nil || last.GetMessage().GetContent()[0].GetText().GetText() != "[工具调用：read]" {
			t.Fatalf("回放孤立调用 %v", last)
		}
		call, result, question := sent.Items[0], sent.Items[1], sent.Items[2]
		if tc.tools {
			if call.GetToolCall().GetRawArguments() != "{}" || !result.GetToolResult().GetIsError() || len(sent.Tools) != 1 || sent.GetToolChoice().GetName() != "read" {
				t.Fatal("未保留调用、结果及工具选择")
			}
		} else if len(sent.Tools) != 0 || sent.ToolChoice != nil || call.GetMessage().GetRole() != commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT || call.GetMessage().GetContent()[0].GetText().GetText() != "[工具调用：read]" || result.GetMessage().GetRole() != commonv1.MessageRole_MESSAGE_ROLE_USER || result.GetMessage().GetContent()[0].GetText().GetText() != "[工具错误]" {
			t.Fatal("未正确降级工具历史")
		}
		parts := result.GetMessage().GetContent()
		if tc.tools {
			parts = result.GetToolResult().GetContent()
		}
		for _, part := range []*commonv1.MessageContent{parts[len(parts)-1], question.GetMessage().GetContent()[0]} {
			if tc.vision && (part.GetImage().GetAttachmentId() != "file" || len(sent.ImageHandles) != 1) || !tc.vision && (part.GetText().GetText() != "[图片]" || len(sent.ImageHandles) != 0) {
				t.Fatal("用户或工具图片没有按能力回放")
			}
		}
	}
	if !proto.Equal(req, saved) {
		t.Fatal("原始历史发生变化")
	}
	req.NewUserItemId = "q"
	caller.SetCapabilities(t, req.Model, false, false, "{}")
	if finish, _ := caller.Chat(t, req); finish.GetError().GetCode() != "MODEL_VISION_UNSUPPORTED" {
		t.Fatalf("新提问图片必须拒绝：%v", finish)
	}
	caller.SetCapabilities(t, req.Model, true, true, "{}")
	req.ToolChoice.Name = "unknown"
	if finish, _ := caller.Chat(t, req); finish.GetError().GetCode() != "MODEL_TOOL_CHOICE_INVALID" {
		t.Fatalf("指定了未下发工具：%v", finish)
	}
}

// 使用真实授权表，只在签发完成与返回 RPC 回执之间暂停。
type pausedStorage struct {
	sdk.Plugin
	sdk.Host
	storagev1.StorageServiceServer
	issued, revoked chan string
	release         chan struct{}
}

func (p *pausedStorage) Start(ctx context.Context, host sdk.Host) error {
	p.Host = host
	return p.Plugin.Start(ctx, p)
}

func (p *pausedStorage) RegisterService(desc *grpc.ServiceDesc, server any) {
	p.StorageServiceServer = server.(storagev1.StorageServiceServer)
	p.Host.RegisterService(desc, p)
}

func (p *pausedStorage) DelegateBlobHandle(ctx context.Context, req *storagev1.DelegateBlobHandleRequest) (*storagev1.DelegateBlobHandleResponse, error) {
	grant, err := p.StorageServiceServer.DelegateBlobHandle(ctx, req)
	if err != nil {
		return nil, err
	}
	p.issued <- grant.GetHandle()
	select {
	case <-p.release:
		return grant, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (p *pausedStorage) RevokeBlobHandle(ctx context.Context, req *storagev1.RevokeBlobHandleRequest) (*storagev1.RevokeBlobHandleResponse, error) {
	resp, err := p.StorageServiceServer.RevokeBlobHandle(ctx, req)
	if err == nil {
		p.revoked <- req.GetHandle()
	}
	return resp, err
}

func TestCancelDuringImageDelegation(t *testing.T) {
	storage := &pausedStorage{Plugin: plugintest.NewStorage(t.TempDir()), issued: make(chan string, 2), revoked: make(chan string, 2), release: make(chan struct{})}
	caller, provider, req := startImageChat(t, storage)
	req.ImageHandles["second"] = caller.Image(t, []byte("另一附件"))
	msg := req.Items[0].GetMessage()
	msg.Content = append(msg.Content, &commonv1.MessageContent{Content: &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: "second"}}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream, err := caller.Models.Chat(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var child string
	select {
	case child = <-storage.issued:
	case <-time.After(5 * time.Second):
		t.Fatal("未签发第一个子句柄")
	}
	cancel()
	if _, err := stream.Recv(); status.Code(err) != codes.Canceled {
		t.Fatalf("未收到取消：%v", err)
	}
	// 等待取消传至进程外的 models，再允许存储服务返回签发回执。
	time.Sleep(200 * time.Millisecond)
	close(storage.release)
	select {
	case revoked := <-storage.revoked:
		if revoked != child || len(storage.issued) != 0 || len(provider.requests) != 0 {
			t.Fatal("取消后应仅回收第一个子句柄，不得继续转授或调用提供方")
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("取消后签发 %d 个子句柄，吊销 0 个", 1+len(storage.issued))
	}
}
