//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestModelsResponsesReplayAndCompatibility(t *testing.T) {
	const modelID, encrypted = "gpt-6.1-terra", "密文+/_-=="
	fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{
		{
			Chunks: []fakemodel.Chunk{
				{Reasoning: "核对"}, {Reasoning: "上下文", Text: "你"}, {Text: "好"},
			},
			Usage: &fakemodel.Usage{
				InputTokens: 20, OutputTokens: 8, CachedInputTokens: 12, ThinkingTokens: 5,
			},
			EncryptedReasoningContent: encrypted,
		},
		{Chunks: []fakemodel.Chunk{{Text: "同模型追问"}}},
		{Chunks: []fakemodel.Chunk{{Text: "换模型追问"}}},
		{Chunks: []fakemodel.Chunk{{Text: "换服务追问"}}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(fake)
	defer upstream.Close()
	caller := &settingsProbe{}
	if err := plugintest.Start(t, plugintest.Options{}, storage.New("test", t.TempDir()), secrets.New("test"),
		egress.New("test"), llmapi.New("test"), models.New("test"), caller); err != nil {
		t.Fatal(err)
	}
	ctx := caller.host.WithRequester(t.Context(), &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
	routes, err := caller.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	var settings http.Handler
	for _, route := range routes {
		if route.PluginID == "models" {
			settings = httpx.RouteHandler(serverv1.NewRouteProviderClient(route.Conn), slog.New(slog.DiscardHandler))
		}
	}
	if settings == nil {
		t.Fatal("找不到模型设置入口")
	}
	configure := func(method, path, body string, want int) json.RawMessage {
		t.Helper()
		w := httptest.NewRecorder()
		settings.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s %s 返回 HTTP %d，期望 %d：%s", method, path, w.Code, want, w.Body)
		}
		var reply struct{ Data json.RawMessage }
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply.Data
	}
	configure(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":"openai","baseUrl":%q,"compatibility":{"supportsMaxOutputTokens":"false"}}`, upstream.URL), http.StatusUnprocessableEntity)
	create := func(body string) *commonv1.ModelRef {
		t.Helper()
		var created modelsv1.CreateProviderResponse
		if err := protojson.Unmarshal(configure(http.MethodPost, modelProvidersAPI, body, http.StatusCreated), &created); err != nil {
			t.Fatal(err)
		}
		return created.GetModel().GetRef()
	}
	ref := create(fmt.Sprintf(`{"preset":"openai","baseUrl":%q,"apiKey":"test-key","headers":{"X-Test-Project":"responses"}}`, upstream.URL))
	providerPath := modelProvidersAPI + "/" + ref.GetProviderId()
	configure(http.MethodPost, providerPath+"/models", `{"modelIds":["other-model"]}`, http.StatusCreated)
	other := &commonv1.ModelRef{ProviderId: ref.GetProviderId(), ModelId: "other-model"}
	otherProvider := create(fmt.Sprintf(`{"name":"另一服务","modelId":%q,"baseUrl":%q,"protocol":"MODEL_PROTOCOL_RESPONSES","compatibility":{"supportsMaxOutputTokens":false}}`,
		ref.GetModelId(), upstream.URL))

	conn, err := caller.host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	client := modelsv1.NewModelServiceClient(conn)
	invalid, err := client.Chat(ctx, &modelsv1.ChatRequest{Model: ref, MaxOutputTokens: 15})
	if err != nil {
		t.Fatal(err)
	}
	value, err := invalid.Recv()
	if err != nil || value.GetEvent().GetRunFinished().GetError().GetCode() != "MODEL_INVALID_REQUEST" {
		t.Fatalf("Responses 未拒绝低于协议最小值的输出上限：%v，%v", value, err)
	}
	chat := func(model *commonv1.ModelRef, items []*commonv1.ConversationItem, effort string) []*commonv1.RunEvent {
		t.Helper()
		stream, err := client.Chat(ctx, &modelsv1.ChatRequest{Model: model, Items: items,
			SystemPrompt: "请用中文回答", ThinkingLevel: effort, MaxOutputTokens: 256})
		if err != nil {
			t.Fatal(err)
		}
		var events []*commonv1.RunEvent
		for {
			value, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			events = append(events, value.GetEvent())
		}
		if len(events) == 0 || events[len(events)-1].GetRunFinished().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("模型调用未完成：%v", events)
		}
		return events
	}
	question := &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
		Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: []*commonv1.MessageContent{
			{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: "你好？"}}},
		},
	}}}
	events := chat(ref, []*commonv1.ConversationItem{question}, "high")
	if len(events) != 10 {
		t.Fatalf("Responses 条目生命周期不完整：%v", events)
	}
	thinkingID, messageID := events[0].GetItemStarted().GetId(), events[3].GetItemStarted().GetId()
	thinking, message := events[6].GetItemCompleted(), events[7].GetItemCompleted()
	if thinkingID == "" || messageID == "" || thinkingID == messageID ||
		events[0].GetItemStarted().GetThinking() == nil ||
		events[3].GetItemStarted().GetMessage().GetRole() != commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT ||
		thinking.GetId() != thinkingID || message.GetId() != messageID ||
		thinking.GetThinking().GetText() != "核对上下文" ||
		len(message.GetMessage().GetContent()) != 1 || message.GetMessage().GetContent()[0].GetText().GetText() != "你好" ||
		!proto.Equal(thinking.GetProviderData().GetModel(), ref) {
		t.Fatalf("Responses 条目开始或完成内容不正确：%v", events)
	}
	for index, delta := range map[int]*commonv1.ItemDelta{
		1: {ItemId: thinkingID, Thinking: "核对"}, 2: {ItemId: thinkingID, Thinking: "上下文"},
		4: {ItemId: messageID, Text: "你"}, 5: {ItemId: messageID, Text: "好"},
	} {
		if !proto.Equal(events[index].GetItemDelta(), delta) {
			t.Fatalf("第 %d 个事件的增量不正确：%v", index, events[index])
		}
	}
	if usage := events[8].GetUsage(); !proto.Equal(usage, &commonv1.TokenUsage{
		InputTokens: 20, OutputTokens: 8, TotalTokens: 28, CachedInputTokens: 12, ThinkingTokens: 5,
	}) || events[9].GetRunFinished().GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("用量或结束原因不正确：%v", events[8:])
	}

	configure(http.MethodPut, providerPath+"/models?modelId="+modelID,
		`{"name":"OpenAI 模型","isEnabled":true,"compatibility":{"supportsMaxOutputTokens":false}}`, http.StatusOK)
	history := []*commonv1.ConversationItem{question, thinking, message, question}
	chat(ref, history, "none")
	chat(other, history, "")
	chat(otherProvider, history, "")
	requests := fake.Requests()
	if len(requests) != 4 {
		t.Fatalf("四轮会话期望四次请求，实际 %d 次", len(requests))
	}
	type inputItem struct {
		Type             string `json:"type"`
		ID               string `json:"id"`
		Role             string `json:"role"`
		Content          string `json:"content"`
		EncryptedContent string `json:"encrypted_content"`
		Summary          []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"summary"`
	}
	for i, request := range requests {
		var body struct {
			Model           string
			Input           []inputItem
			Instructions    string
			Stream          bool
			Store           *bool
			Include         []string
			MaxOutputTokens *int32 `json:"max_output_tokens"`
			Reasoning       *struct{ Effort, Summary string }
		}
		if err := json.Unmarshal(request.Body, &body); err != nil {
			t.Fatal(err)
		}
		if request.Method != http.MethodPost || request.Path != "/responses" ||
			body.Model != []*commonv1.ModelRef{ref, ref, other, otherProvider}[i].GetModelId() ||
			body.Store == nil || *body.Store || !body.Stream || body.Instructions != "请用中文回答" ||
			len(body.Include) != 1 || body.Include[0] != "reasoning.encrypted_content" {
			t.Fatalf("第 %d 轮 Responses 请求不正确：%s %s", i+1, request.Path, request.Body)
		}
		if wantLimit := i == 0 || i == 2; wantLimit && (body.MaxOutputTokens == nil || *body.MaxOutputTokens != 256) ||
			!wantLimit && body.MaxOutputTokens != nil {
			t.Fatalf("第 %d 轮输出上限未应用兼容开关：%s", i+1, request.Body)
		}
		switch i {
		case 0:
			if request.Header.Get("Authorization") != "Bearer test-key" || request.Header.Get("X-Test-Project") != "responses" ||
				body.Reasoning == nil || body.Reasoning.Effort != "high" || body.Reasoning.Summary != "auto" ||
				len(body.Input) != 1 || body.Input[0].Role != "user" || body.Input[0].Content != "你好？" {
				t.Fatalf("首轮没有发送思考设置、请求头或提问：%s", request.Body)
			}
		case 1:
			if body.Reasoning == nil || body.Reasoning.Effort != "none" || body.Reasoning.Summary != "" || len(body.Input) != 4 {
				t.Fatalf("同模型追问的思考设置或历史不正确：%s", request.Body)
			}
			item := body.Input[1]
			if item.Type != "reasoning" || item.ID != "rs-fake-1" || item.EncryptedContent != encrypted ||
				len(item.Summary) != 1 || item.Summary[0].Type != "summary_text" || item.Summary[0].Text != "核对上下文" {
				t.Fatalf("同模型追问没有完整回传推理条目：%s", request.Body)
			}
			if body.Input[2].Role != "assistant" || body.Input[2].Content != "你好" || body.Input[3].Role != "user" {
				t.Fatalf("同模型追问的会话历史不正确：%s", request.Body)
			}
		default:
			if body.Reasoning != nil || len(body.Input) != 3 || body.Input[1].Role != "assistant" || body.Input[1].Content != "你好" ||
				strings.Contains(string(request.Body), "encrypted_content\":") || strings.Contains(string(request.Body), "核对上下文") {
				t.Fatalf("换模型后历史或专有数据过滤不正确：%s", request.Body)
			}
		}
	}
}

func TestConsoleOpenAIResponsesPreset(t *testing.T) {
	const encrypted = "console-encrypted"
	upstream := startFakeModelWithScript(t, fakemodel.Script{
		Models: []string{"gpt-6.1-terra"},
		Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{{Reasoning: "会话思考摘要"}, {Text: "Responses 会话回答"}}, EncryptedReasoningContent: encrypted},
			{Chunks: []fakemodel.Chunk{{Text: "Responses 会话追问"}}},
		},
	})
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		var provider modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":"openai","baseUrl":%q,"apiKey":"openai-fake-key"}`, upstream), http.StatusCreated, &provider)
		if provider.GetProvider().GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES ||
			provider.GetModel().GetRef().GetModelId() != "gpt-6.1-terra" {
			t.Fatalf("OpenAI 预设没有填充 Responses 协议和模型：%v", &provider)
		}
		path := modelProvidersAPI + "/" + provider.GetProvider().GetId()
		var remote modelsv1.ListModelsResponse
		api.json(http.MethodPost, path+"/remote-models", "", http.StatusOK, &remote)
		if len(remote.GetItems()) != 1 || !proto.Equal(remote.GetItems()[0].GetRef(), provider.GetModel().GetRef()) {
			t.Fatalf("Responses 模型列表不正确：%v", &remote)
		}
		var probe modelsv1.TestConnectionResponse
		api.json(http.MethodPost, path+"/test-connection", "", http.StatusOK, &probe)
		if probe.GetError() != nil {
			t.Fatalf("Responses 连接测试失败：%v", &probe)
		}
		conversation := api.create()
		stream := api.subscribe(conversation)
		defer stream.close()
		api.ask(conversation, "从 OpenAI 预设发起会话")
		thinking := stream.until("item_completed").GetRun().GetItemCompleted()
		answer := stream.until("item_completed").GetRun().GetItemCompleted()
		finished := stream.until("run_finished").GetRun().GetRunFinished()
		if thinking.GetThinking().GetText() != "会话思考摘要" ||
			len(answer.GetMessage().GetContent()) != 1 || answer.GetMessage().GetContent()[0].GetText().GetText() != "Responses 会话回答" ||
			finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("Responses 会话结果不正确：%v，%v，%v", thinking, answer, finished)
		}
		journal, err := os.ReadFile(conversationLogPath(t, dataDir, strings.TrimPrefix(conversation, conversationsAPI+"/")))
		if err != nil {
			t.Fatal(err)
		}
		var persisted *commonv1.ProviderData
		for line := range strings.SplitSeq(strings.TrimSpace(string(journal)), "\n") {
			var record conversationsv1.ConversationEvent
			if err := protojson.Unmarshal([]byte(line), &record); err != nil {
				t.Fatal(err)
			}
			if item := record.GetRun().GetItemCompleted(); item.GetId() == thinking.GetId() {
				persisted = item.GetProviderData()
			}
		}
		if persisted == nil || !proto.Equal(persisted, thinking.GetProviderData()) {
			t.Fatal("会话日志未保存完成的推理条目及其专有数据")
		}
		api.ask(conversation, "继续追问")
		stream.until("run_finished")
		status, body, err := request(ctx, client, http.MethodGet, upstream+"/__fakemodel/requests")
		var requests []struct {
			Input []struct {
				EncryptedContent string `json:"encrypted_content"`
			}
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &requests) != nil || len(requests) != 2 {
			t.Fatalf("读取 Responses 两轮网络请求失败：HTTP %d，%v", status, err)
		}
		for _, input := range requests[1].Input {
			if input.EncryptedContent == encrypted {
				return
			}
		}
		t.Fatal("后续会话请求未原样回传保存的加密推理内容")
	})
}
