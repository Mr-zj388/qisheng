//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type settingsProbe struct {
	host sdk.Host
}

func (p *settingsProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "server", Permissions: &kernelv1.Permissions{SetRequester: true}, Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
		{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName, Optional: true},
	}}
}

func (p *settingsProbe) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	return nil
}

type providerProbe struct {
	modelsv1.UnimplementedProviderServer
	calls chan *modelsv1.ProviderChatRequest
}

func (*providerProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "testmodeladapter", Provides: []*kernelv1.ServiceProvision{
		{ServiceName: modelsv1.Provider_ServiceDesc.ServiceName},
	}}
}

func (p *providerProbe) Start(_ context.Context, host sdk.Host) error {
	modelsv1.RegisterProviderServer(host, p)
	return nil
}

func (*providerProbe) Describe(context.Context, *modelsv1.DescribeRequest) (*modelsv1.DescribeResponse, error) {
	return &modelsv1.DescribeResponse{Protocols: []modelsv1.ModelProtocol{
		modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI,
	}}, nil
}

func (p *providerProbe) Chat(request *modelsv1.ProviderChatRequest, stream modelsv1.Provider_ChatServer) error {
	p.calls <- request
	return stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{
		RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED},
	}}})
}

func TestModelSettingsResolveCompatibilityAndValidateChat(t *testing.T) {
	caller := &settingsProbe{}
	adapter := &providerProbe{calls: make(chan *modelsv1.ProviderChatRequest, 2)}
	if err := plugintest.Start(t, plugintest.Options{}, storage.New("test", t.TempDir()), secrets.New("test"), adapter, models.New("test"), caller); err != nil {
		t.Fatal(err)
	}
	routes, err := caller.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(routes) != 1 {
		t.Fatalf("取得模型设置 HTTP 入口：%v，%v", routes, err)
	}
	ctx := caller.host.WithRequester(t.Context(), &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
	httpHandler := httpx.RouteHandler(serverv1.NewRouteProviderClient(routes[0].Conn), slog.New(slog.NewTextHandler(io.Discard, nil)))
	httpCall := func(method, target, body string, want int) json.RawMessage {
		t.Helper()
		request := httptest.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
		output := httptest.NewRecorder()
		httpHandler.ServeHTTP(output, request)
		if output.Code != want || strings.Contains(output.Body.String(), "test-provider-secret") {
			t.Fatalf("%s %s 得到 HTTP %d 或泄露密钥：%s", method, target, output.Code, output.Body)
		}
		var envelope struct{ Data json.RawMessage }
		if err := json.Unmarshal(output.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		return envelope.Data
	}
	const collection = "/api/models/providers"
	for _, header := range []string{"Authorization", "Proxy-Authorization", "Cookie", "x-aPi-KeY", "Api-Key", "x-GOoG-API-keY", "X-AUTH-Token", "ocp-apim-subscription-key"} {
		httpCall(http.MethodPost, collection, `{"preset":"deepseek","headers":{"`+header+`":"test-provider-secret"}}`, http.StatusUnprocessableEntity)
	}
	var added modelsv1.CreateProviderResponse
	data := httpCall(http.MethodPost, collection, `{
		"preset":"deepseek","apiKey":"test-provider-secret","headers":{"X-Route":"configured"},
		"compatibility":{"supportsUsageInStreaming":false}
	}`, http.StatusCreated)
	if err := protojson.Unmarshal(data, &added); err != nil {
		t.Fatal(err)
	}
	ref := added.GetModel().GetRef()
	providerPath := collection + "/" + ref.GetProviderId()
	httpCall(http.MethodPut, providerPath, `{"name":"DeepSeek","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":"https://api.deepseek.com","headers":{"X-Goog-Api-Key":"test-provider-secret"}}`, http.StatusUnprocessableEntity)
	item := providerPath + "/models?modelId=" + ref.GetModelId()
	httpCall(http.MethodDelete, providerPath+"/models?modelId=", "", http.StatusUnprocessableEntity)
	httpCall(http.MethodDelete, item+"&modelId=..", "", http.StatusUnprocessableEntity)
	httpCall(http.MethodDelete, item+"&modelId=%gg", "", http.StatusUnprocessableEntity)
	httpCall(http.MethodPut, item, `{
		"name":"能力已调整","isEnabled":true,"capabilityOverrides":{"maxOutputTokens":256,"supportsImageInput":false,"supportsTools":false,"thinking":{}},
		"compatibility":{"maxTokensField":"max_completion_tokens","supportsDeveloperRole":true}
	}`, http.StatusOK)

	conn, err := caller.host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	client := modelsv1.NewModelServiceClient(conn)
	chat := func(request *modelsv1.ChatRequest) *commonv1.RunFinished {
		t.Helper()
		if request.Model == nil {
			request.Model = ref
		}
		stream, err := client.Chat(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		response, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		return response.GetEvent().GetRunFinished()
	}
	if result := chat(&modelsv1.ChatRequest{}); result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
		t.Fatalf("有效请求失败：%v", result)
	}
	got := <-adapter.calls
	provider := got.GetProvider().GetConfig()
	compat := got.GetModel().GetCompatibility().GetFields()
	if got.GetProvider().GetApiKey() != "test-provider-secret" || provider.GetHeaders()["X-Route"] != "configured" ||
		provider.GetCompatibility().GetFields()["maxTokensField"].GetStringValue() != "max_tokens" ||
		compat["maxTokensField"].GetStringValue() != "max_completion_tokens" || !compat["supportsDeveloperRole"].GetBoolValue() ||
		compat["supportsUsageInStreaming"] == nil || compat["supportsUsageInStreaming"].GetBoolValue() ||
		compat["thinkingFormat"].GetStringValue() != "deepseek" || got.GetChat().GetMaxOutputTokens() != 256 {
		t.Fatalf("提供方收到的兼容配置或输出上限不正确：%v，%v", provider, got.GetModel())
	}

	picture := &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
		Role:    commonv1.MessageRole_MESSAGE_ROLE_USER,
		Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: "image"}}}},
	}}}
	tool := &commonv1.ConversationItem{Content: &commonv1.ConversationItem_ToolCall{ToolCall: &commonv1.ToolCallItem{Name: "tool"}}}
	for _, request := range []*modelsv1.ChatRequest{
		{ThinkingLevel: "high"},
		{MaxOutputTokens: 257},
		{MaxOutputTokens: -1},
		{Items: []*commonv1.ConversationItem{picture}},
		{Items: []*commonv1.ConversationItem{tool}},
	} {
		if result := chat(request); result.GetError().GetCode() != "MODEL_INVALID_REQUEST" {
			t.Fatalf("模型能力校验接受了无效请求：%v，%v", request, result)
		}
	}
	select {
	case request := <-adapter.calls:
		t.Fatalf("无效请求到达提供方：%v", request.GetChat())
	default:
	}

	t.Run("Gemini 更换模型后过滤思考与签名", func(t *testing.T) {
		data := httpCall(http.MethodPost, collection, `{"preset":"google"}`, http.StatusCreated)
		var provider modelsv1.CreateProviderResponse
		if err := protojson.Unmarshal(data, &provider); err != nil {
			t.Fatal(err)
		}
		original := provider.GetModel().GetRef()
		changed := &commonv1.ModelRef{ProviderId: original.GetProviderId(), ModelId: "gemini-other"}
		httpCall(http.MethodPost, collection+"/"+original.GetProviderId()+"/models", `{"modelIds":["gemini-other"]}`, http.StatusCreated)
		status := commonv1.ItemStatus_ITEM_STATUS_COMPLETED
		private := &commonv1.ProviderData{Model: original, Data: []byte(`[{"text":"回答","thoughtSignature":"AQI="}]`)}
		answer := &commonv1.ConversationItem{
			Id: "answer", Status: status, Model: original, ProviderData: private,
			Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
				Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT,
				Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{
					Text: &commonv1.TextContent{Text: "回答"},
				}}},
			}},
		}
		thought := &commonv1.ConversationItem{
			Id: "thought", Status: status, Model: original,
			Content: &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: "思考"}},
		}
		items := []*commonv1.ConversationItem{thought, answer}
		if result := chat(&modelsv1.ChatRequest{Model: original, Items: items}); result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("同模型请求失败：%v", result)
		}
		same := (<-adapter.calls).GetChat().GetItems()
		if len(same) != 2 || !proto.Equal(same[0], thought) || !proto.Equal(same[1], answer) {
			t.Fatalf("同模型应保留思考及签名：%v", same)
		}
		if result := chat(&modelsv1.ChatRequest{Model: changed, Items: items}); result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("换模型请求失败：%v", result)
		}
		next := (<-adapter.calls).GetChat().GetItems()
		want := proto.CloneOf(answer)
		want.ProviderData = nil
		if len(next) != 1 || !proto.Equal(next[0], want) {
			t.Fatalf("换模型应只传去掉签名的回答：%v", next)
		}
	})
}
