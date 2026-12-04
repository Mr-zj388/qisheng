package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/proto"
)

type modelTestCaller struct {
	host   sdk.Host
	client modelsv1.ModelServiceClient
}

func (*modelTestCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "server", Version: "0.0.0", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
	}
}

func (c *modelTestCaller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.host, c.client = host, modelsv1.NewModelServiceClient(conn)
	return nil
}

func (c *modelTestCaller) register(t *testing.T, baseURL string) *commonv1.ModelRef {
	t.Helper()
	providers, err := c.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range providers {
		if provider.PluginID != "models" {
			continue
		}
		ctx := c.host.WithRequester(t.Context(), &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_CLI,
		})
		payload := fmt.Sprintf(`{"name":"契约假模型","baseUrl":%q,"modelId":"demo","apiKey":"test-only-key","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS"}`, baseURL)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/models/providers", strings.NewReader(payload))
		w := httptest.NewRecorder()
		httpx.RouteHandler(serverv1.NewRouteProviderClient(provider.Conn), c.host.Logger()).ServeHTTP(w, req)
		if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "test-only-key") {
			t.Fatalf("登记测试模型失败：HTTP %d %s", w.Code, w.Body)
		}
		ref, err := c.client.GetDefaultModel(ctx, &modelsv1.GetDefaultModelRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return ref.GetModel().GetRef()
	}
	t.Fatal("模型插件未登记 HTTP 接口")
	return nil
}

func (c *modelTestCaller) chat(t *testing.T, request *modelsv1.ChatRequest) (*commonv1.RunFinished, []*commonv1.ConversationItem) {
	t.Helper()
	stream, err := c.client.Chat(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	var finished *commonv1.RunFinished
	var items []*commonv1.ConversationItem
	for {
		response, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if event := response.GetEvent().GetRunFinished(); event != nil {
			finished = event
		}
		if item := response.GetEvent().GetItemCompleted(); item != nil {
			items = append(items, item)
		}
	}
	if finished == nil {
		t.Fatal("模型流缺少结束事件")
	}
	return finished, items
}

func TestModelChatReasons(t *testing.T) {
	cases := []struct {
		name   string
		fault  fakemodel.Fault
		code   commonv1.ModelErrorCode
		retry  bool
		after  int64
		output bool
	}{
		{"拒绝凭据", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 403}, commonv1.ModelErrorCode_MODEL_AUTH_FAILED, false, 0, false},
		{"模型不存在", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 404}, commonv1.ModelErrorCode_MODEL_NOT_FOUND, false, 0, false},
		{"限流", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429, RetryAfter: "4"}, commonv1.ModelErrorCode_MODEL_RATE_LIMITED, true, 4000, false},
		{"服务错误", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 502}, commonv1.ModelErrorCode_MODEL_SERVER_ERROR, true, 0, false},
		{"服务暂不可用", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 503, RetryAfter: "7"}, commonv1.ModelErrorCode_MODEL_SERVER_ERROR, true, 7000, false},
		{"超出上下文", fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}, commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW, false, 0, false},
		{"输出后断流", fakemodel.Fault{Kind: fakemodel.FaultDisconnect, AfterChunks: 1}, commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR, true, 0, true},
	}
	script := fakemodel.Script{Models: []string{"demo"}}
	for _, test := range cases {
		script.Responses = append(script.Responses, fakemodel.Response{
			Fault: &test.fault, Chunks: []fakemodel.Chunk{{Text: "输出片段"}},
		})
	}
	fake, err := fakemodel.New(script, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(fake)
	defer upstream.Close()
	caller := &modelTestCaller{}
	if err := plugintest.Start(t, plugintest.Options{}, storage.New("0.0.0", t.TempDir()),
		secrets.New("0.0.0"), egress.New("0.0.0"), models.New("0.0.0"), llmapi.New("0.0.0"), caller); err != nil {
		t.Fatal(err)
	}
	ref := caller.register(t, upstream.URL)
	base := &modelsv1.ChatRequest{Model: ref, ThinkingLevel: "high"}
	if finished, _ := caller.chat(t, base); finished.GetError().GetCode() != "MODEL_INVALID_REQUEST" {
		t.Fatalf("不支持的思考档位应在出网前被拒绝：%v", finished)
	}
	base.ThinkingLevel = ""
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			finished, _ := caller.chat(t, base)
			reason := finished.GetError()
			if reason.GetCode() != test.code.String() || reason.GetRetryable() != test.retry ||
				reason.GetRetryAfterMs() != test.after || reason.GetHasOutput() != test.output {
				t.Fatalf("错误原因不符：%v", reason)
			}
		})
	}
	requests := fake.Requests()
	if len(requests) != len(cases) {
		t.Fatalf("每次模型调用只应出网一次，实际 %d 次", len(requests))
	}
	for _, request := range requests {
		if request.Header.Get("Authorization") != "Bearer test-only-key" ||
			request.Path != "/chat/completions" || (!strings.Contains(string(request.Body), `"include_usage":true`) || !strings.Contains(string(request.Body), `"max_completion_tokens":4096`)) {
			t.Fatal("上游没有收到登记的凭据、标准流式请求、用量选项及默认输出上限")
		}
	}
}

type modelCaptureProvider struct {
	modelsv1.UnimplementedProviderServer
	next *modelsv1.ProviderChatRequest
}

func (*modelCaptureProvider) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "capture", Version: "0.0.0",
		Provides: []*kernelv1.ServiceProvision{{ServiceName: modelsv1.Provider_ServiceDesc.ServiceName}},
	}
}

func (p *modelCaptureProvider) Start(_ context.Context, host sdk.Host) error {
	modelsv1.RegisterProviderServer(host, p)
	return nil
}

func (*modelCaptureProvider) Describe(context.Context, *modelsv1.DescribeRequest) (*modelsv1.DescribeResponse, error) {
	return &modelsv1.DescribeResponse{Protocols: []modelsv1.ModelProtocol{modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS}}, nil
}

func (p *modelCaptureProvider) Chat(request *modelsv1.ProviderChatRequest, stream modelsv1.Provider_ChatServer) error {
	p.next = request
	if len(request.GetChat().GetItems()) == 0 {
		model := request.GetChat().GetModel()
		item := &commonv1.ConversationItem{Id: "same-thinking", Model: model,
			ProviderData: &commonv1.ProviderData{Model: model, Data: []byte("当前模型签名")},
			Content:      &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: "当前模型思考"}},
		}
		if err := stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
			Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item},
		}}); err != nil {
			return err
		}
	}
	return stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
		Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}},
	}})
}

func TestModelChatFiltersOtherModelsPrivateData(t *testing.T) {
	caller, provider := &modelTestCaller{}, &modelCaptureProvider{}
	if err := plugintest.Start(t, plugintest.Options{}, storage.New("0.0.0", t.TempDir()),
		secrets.New("0.0.0"), models.New("0.0.0"), caller, provider); err != nil {
		t.Fatal(err)
	}
	ref := caller.register(t, "http://127.0.0.1:1")
	result, output := caller.chat(t, &modelsv1.ChatRequest{Model: ref})
	if result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED || len(output) != 1 {
		t.Fatalf("生成当前模型的历史失败：%v，%v", result, output)
	}
	same := output[0]
	revision := same.GetProviderData().GetProviderRevision()
	if revision <= 0 {
		t.Fatal("生成的历史未标记服务修订号")
	}
	other := &commonv1.ModelRef{ProviderId: "other-service", ModelId: ref.GetModelId()}
	legacy := proto.CloneOf(same)
	legacy.Id = "unbound-thinking"
	legacy.ProviderData.ProviderRevision = 0
	request := &modelsv1.ChatRequest{Model: ref, Items: []*commonv1.ConversationItem{
		{Id: "old-thinking", Model: other, ProviderData: &commonv1.ProviderData{Model: other, ProviderRevision: revision},
			Content: &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: "私有思考"}}},
		{Id: "old-message", Model: other, ProviderData: &commonv1.ProviderData{Model: other, Data: []byte("前一个模型签名"), ProviderRevision: revision},
			Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT}}},
		legacy,
		same,
	}}
	if result, _ := caller.chat(t, request); result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
		t.Fatalf("模型推进失败：%v", result)
	}
	items := provider.next.GetChat().GetItems()
	if len(items) != 2 || items[0].GetId() != "old-message" || items[0].GetProviderData() != nil ||
		items[1].GetId() != "same-thinking" || string(items[1].GetProviderData().GetData()) != "当前模型签名" {
		t.Fatal("提供方收到的上下文没有按生成模型过滤思考与专有数据")
	}
}
