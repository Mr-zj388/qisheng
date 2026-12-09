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
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const anthropicPreset = "anthropic-messages"

func TestConsoleAnthropicPresetConversation(t *testing.T) {
	upstream := startFakeModelWithScript(t, fakemodel.Script{
		Models: []string{"claude-haiku-5-5", "local-model"},
		Responses: []fakemodel.Response{{
			Chunks: []fakemodel.Chunk{
				{Reasoning: "先核对来源", Signature: "test-signature"},
				{Text: "第一段"}, {Text: "，第二段", BeforeGate: "anthropic-tail"},
			},
			Usage: &fakemodel.Usage{InputTokens: 20, OutputTokens: 10},
		}},
		TitleResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "Anthropic 会话标题"}}}},
	})
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		var added modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":%q,"apiKey":"fake-anthropic","baseUrl":%q}`, anthropicPreset, upstream), http.StatusCreated, &added)
		if added.GetProvider().GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES ||
			added.GetModel().GetRef().GetModelId() != "claude-haiku-5-5" || !added.GetHasApiKey() {
			t.Fatalf("Anthropic 预设没有正确登记：%v", &added)
		}
		path := modelProvidersAPI + "/" + added.GetProvider().GetId()
		var remote modelsv1.ListModelsResponse
		api.json(http.MethodPost, path+"/remote-models", "", http.StatusOK, &remote)
		if len(remote.GetItems()) != 2 || remote.GetItems()[0].GetNeedsCapabilityConfirmation() ||
			!remote.GetItems()[1].GetNeedsCapabilityConfirmation() {
			t.Fatalf("模型列表未使用预设能力和保守默认值：%v", &remote)
		}
		var connection modelsv1.TestConnectionResponse
		api.json(http.MethodPost, path+"/test-connection", "", http.StatusOK, &connection)
		if connection.GetError() != nil || connection.GetRevision() == 0 {
			t.Fatalf("Anthropic 连接测试失败：%v", &connection)
		}
		conversation := api.create()
		stream := api.subscribe(conversation)
		defer stream.close()
		api.json(http.MethodPost, conversation+"/ask", `{"text":"请分两段回答","thinkingLevel":"low"}`, http.StatusAccepted, nil)
		if delta := stream.until("item_delta").GetRun().GetItemDelta(); delta.GetThinking() != "先核对来源" {
			t.Fatalf("SSE 未发送思考增量：%v", delta)
		}
		if delta := stream.until("item_delta").GetRun().GetItemDelta(); delta.GetText() != "第一段" {
			t.Fatalf("放行前未收到首段文本：%v", delta)
		}
		api.releaseGate(upstream, "anthropic-tail")
		if delta := stream.until("item_delta").GetRun().GetItemDelta(); delta.GetText() != "，第二段" {
			t.Fatalf("放行后未收到后续文本：%v", delta)
		}
		thought := stream.until("item_completed").GetRun().GetItemCompleted()
		if thought.GetThinking().GetText() != "先核对来源" || thought.GetProviderData() != nil {
			t.Fatalf("SSE 应发送可见思考条目并省略专有数据：%v", thought)
		}
		answer := stream.until("item_completed").GetRun().GetItemCompleted()
		finished := stream.until("run_finished").GetRun().GetRunFinished()
		if !proto.Equal(answer.GetModel(), added.GetModel().GetRef()) ||
			answer.GetMessage().GetContent()[0].GetText().GetText() != "第一段，第二段" ||
			finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("Anthropic 会话未正常完成：%v，%v", answer, finished)
		}
		var detail conversationsv1.GetConversationResponse
		api.json(http.MethodGet, conversation, "", http.StatusOK, &detail)
		items := detail.GetItems()
		if len(items) != 3 || !proto.Equal(items[1], thought) || !proto.Equal(items[2], answer) {
			t.Fatalf("会话读取未恢复已保存的条目：%v", &detail)
		}
		journal := conversationLogPath(t, dataDir, detail.GetConversation().GetMetadata().GetId())
		assertAnthropicSignatureInJournal(t, journal, thought.GetId())
		api.waitForTitle(conversation, "Anthropic 会话标题")
		titleRequests := waitForUpstreamRequests(api, upstream, "?purpose=title", 1)
		var titleRequest struct {
			Model     string `json:"model"`
			MaxTokens int32  `json:"max_tokens"`
		}
		if err := json.Unmarshal(titleRequests[0], &titleRequest); err != nil ||
			titleRequest.Model != "claude-haiku-5-5" || titleRequest.MaxTokens != 256 {
			t.Fatalf("标题请求未使用 Anthropic 绑定模型和标题预算：%s，%v", titleRequests[0], err)
		}
		status, body, err := request(ctx, client, http.MethodGet, upstream+"/__fakemodel/requests")
		var calls []struct {
			Model        string                  `json:"model"`
			OutputConfig struct{ Effort string } `json:"output_config"`
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &calls) != nil || len(calls) != 1 ||
			calls[0].Model != "claude-haiku-5-5" || calls[0].OutputConfig.Effort != "low" {
			t.Fatalf("独立假模型没有收到预设模型和思考档位：HTTP %d，%s，%v", status, body, err)
		}
	})
}

func assertAnthropicSignatureInJournal(t *testing.T, path, itemID string) {
	t.Helper()
	journal, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(journal)), "\n") {
		var record conversationsv1.ConversationEvent
		if err := protojson.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		item := record.GetRun().GetItemCompleted()
		if item.GetId() != itemID {
			continue
		}
		if data := item.GetProviderData(); len(data.GetData()) > 0 && proto.Equal(data.GetModel(), item.GetModel()) {
			return
		}
		t.Fatalf("日志中的思考条目缺少带来源的专有数据：%v", item)
	}
	t.Fatal("日志中缺少已完成的思考条目")
}

func TestConsoleAnthropicDropsThinkingAfterPromptChange(t *testing.T) {
	const newPrompt = "改用新的系统提示词。"
	upstream := startFakeModelWithScript(t, fakemodel.Script{
		Models: []string{"claude-haiku-5-5"},
		Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{{Reasoning: "旧提示词下的思考", Signature: "old-prompt-signature"}, {Text: "第一轮可见回答"}}},
			{Chunks: []fakemodel.Chunk{{Reasoning: "新提示词下的思考", Signature: "new-prompt-signature"}, {Text: "第二轮可见回答"}}},
			{Chunks: []fakemodel.Chunk{{Text: "第三轮可见回答"}}},
		},
	})
	testConsoleServe(t, *probePath, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":%q,"baseUrl":%q}`, anthropicPreset, upstream), http.StatusCreated, nil)
		conversation := api.create()
		api.ask(conversation, "第一轮问题")
		api.waitForAnswer(conversation, "第一轮可见回答")
		api.json(http.MethodPut, "/api/agents/default", fmt.Sprintf(`{"systemPrompt":%q}`, newPrompt), http.StatusOK, nil)
		api.ask(conversation, "第二轮问题")
		api.waitForAnswer(conversation, "第二轮可见回答")
		api.ask(conversation, "第三轮问题")
		api.waitForAnswer(conversation, "第三轮可见回答")

		status, body, err := request(ctx, client, http.MethodGet, upstream+"/__fakemodel/requests")
		var calls []struct {
			System   string          `json:"system"`
			Messages json.RawMessage `json:"messages"`
		}
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &calls) != nil || len(calls) != 3 ||
			calls[0].System == "" || calls[0].System == newPrompt {
			t.Fatalf("未录得使用新旧提示词的三轮请求：HTTP %d，%s，%v", status, body, err)
		}
		for index, call := range calls[1:] {
			history := string(call.Messages)
			if call.System != newPrompt || !strings.Contains(history, "第一轮可见回答") ||
				strings.Contains(history, "旧提示词下的思考") || strings.Contains(history, "old-prompt-signature") {
				t.Fatalf("第 %d 轮的历史或提示词错误：%s，%q", index+2, history, call.System)
			}
		}
		if history := string(calls[2].Messages); !strings.Contains(history, "new-prompt-signature") ||
			!strings.Contains(history, "新提示词下的思考") || !strings.Contains(history, "第二轮可见回答") {
			t.Fatalf("第三轮未回传新提示词下的思考和回答：%s", history)
		}
	})
}

func TestConsoleAnthropicStopKeepsReceivedSignature(t *testing.T) {
	upstream := startFakeModelWithScript(t, fakemodel.Script{
		Models: []string{"claude-haiku-5-5"},
		Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{
				{Signature: "opaque/"}, {Signature: "stopped==", Text: "停止前的回答"},
				{Text: "停止后不应收到", BeforeGate: "stop-tail"},
			}},
			{Chunks: []fakemodel.Chunk{{Text: "续写成功"}}},
		},
	})
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":%q,"baseUrl":%q}`, anthropicPreset, upstream), http.StatusCreated, nil)
		conversation := api.create()
		stream := api.subscribe(conversation)
		defer stream.close()
		runID := api.ask(conversation, "请开始回答")
		if start := stream.until("item_started").GetRun().GetItemStarted(); start.GetThinking() == nil || start.GetProviderData() != nil {
			t.Fatalf("只有签名的思考条目应先发开始事件：%v", start)
		}
		if delta := stream.until("item_delta").GetRun().GetItemDelta(); delta.GetText() != "停止前的回答" {
			t.Fatalf("等待暂停前的文本失败：%v", delta)
		}
		api.json(http.MethodPost, conversation+"/runs/"+runID+"/stop", "", http.StatusOK, nil)
		if state := stream.until("run_finished").GetRun().GetRunFinished().GetStatus(); state != commonv1.RunStatus_RUN_STATUS_STOPPED {
			t.Fatalf("会话未停止：%v", state)
		}
		api.json(http.MethodPost, conversation+"/continue", "", http.StatusAccepted, nil)
		api.waitForAnswer(conversation, "续写成功")

		status, body, err := request(ctx, client, http.MethodGet, upstream+"/__fakemodel/requests")
		var calls []struct{ Messages json.RawMessage }
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &calls) != nil || len(calls) != 2 {
			t.Fatalf("未录得停止和续写的请求：HTTP %d，%s，%v", status, body, err)
		}
		history := string(calls[1].Messages)
		if !strings.Contains(history, `"thinking":"","signature":"opaque/stopped=="`) ||
			!strings.Contains(history, "停止前的回答") || strings.Contains(history, "停止后不应收到") {
			t.Fatalf("续写没有使用停止时已收到的完整签名和回答：%s", history)
		}
	})
}

func TestModelChatReplaysAnthropicSignaturesOnlyOnSameModel(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{
			{Reasoning: "精确的思考内容 ", Signature: "opaque/+"},
			{Signature: "abc==", Text: "首轮回答"},
		}},
		{Chunks: []fakemodel.Chunk{{Text: "同模型回答"}}},
		{Chunks: []fakemodel.Chunk{{Text: "换模型回答"}}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(fake)
	defer upstream.Close()
	caller := &settingsProbe{}
	if err := plugintest.Start(t, plugintest.Options{ProfileConfig: storageConfig(t, t.TempDir())}, storage.New("test"), secrets.New("test"),
		egress.New("test"), llmapi.New("test"), models.New("test"), caller); err != nil {
		t.Fatal(err)
	}
	ctx := caller.host.WithRequester(t.Context(), &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
	routes, err := caller.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatalf("取得模型设置 HTTP 入口：%v，%v", routes, err)
	}
	index := slices.IndexFunc(routes, func(route sdk.Provider) bool { return route.PluginID == "models" })
	if index < 0 {
		t.Fatal("模型设置 HTTP 入口未注册")
	}
	httpHandler := httpx.RouteHandler(serverv1.NewRouteProviderClient(routes[index].Conn), slog.New(slog.NewTextHandler(io.Discard, nil)))
	registration := httptest.NewRecorder()
	httpHandler.ServeHTTP(registration, httptest.NewRequestWithContext(ctx, http.MethodPost, modelProvidersAPI,
		strings.NewReader(fmt.Sprintf(`{"preset":%q,"baseUrl":%q}`, anthropicPreset, upstream.URL))))
	var envelope struct{ Data json.RawMessage }
	var added modelsv1.CreateProviderResponse
	if registration.Code != http.StatusCreated || json.Unmarshal(registration.Body.Bytes(), &envelope) != nil ||
		protojson.Unmarshal(envelope.Data, &added) != nil || len(added.GetModels()) < 2 {
		t.Fatalf("未登记两个 Anthropic 模型：HTTP %d，%s", registration.Code, registration.Body)
	}
	conn, err := caller.host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	model := added.GetModel().GetRef()
	client := modelsv1.NewModelServiceClient(conn)
	first := anthropicQuestion("首轮问题")
	history := append([]*commonv1.ConversationItem{first}, chatAnthropicModel(t, ctx, client, &modelsv1.ChatRequest{
		Model: model, Items: []*commonv1.ConversationItem{first}, ThinkingLevel: "high",
	})...)
	if len(history) != 3 || history[1].GetThinking().GetText() != "精确的思考内容 " ||
		!proto.Equal(history[1].GetProviderData().GetModel(), model) {
		t.Fatalf("首轮回答未通过契约暴露思考及来源：%v", history)
	}
	history = append(history, anthropicQuestion("下一轮问题"))
	chatAnthropicModel(t, ctx, client, &modelsv1.ChatRequest{Model: model, Items: history, ThinkingLevel: "high"})
	chatAnthropicModel(t, ctx, client, &modelsv1.ChatRequest{Model: added.GetModels()[1].GetRef(), Items: history})
	calls := fake.Requests()
	if len(calls) != 3 {
		t.Fatalf("假模型收到 %d 次请求，期望 3 次", len(calls))
	}
	moved, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Text: "改址后回答"}}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	newUpstream := httptest.NewServer(moved)
	defer newUpstream.Close()
	update := httptest.NewRecorder()
	httpHandler.ServeHTTP(update, httptest.NewRequestWithContext(ctx, http.MethodPut, modelProvidersAPI+"/"+model.GetProviderId(),
		strings.NewReader(fmt.Sprintf(`{"name":"改址后的服务","protocol":"MODEL_PROTOCOL_ANTHROPIC_MESSAGES","baseUrl":%q}`, newUpstream.URL))))
	if update.Code != http.StatusOK {
		t.Fatalf("修改同一服务地址失败：HTTP %d，%s", update.Code, update.Body)
	}
	chatAnthropicModel(t, ctx, client, &modelsv1.ChatRequest{Model: model, Items: history})
	movedCalls := moved.Requests()
	if len(movedCalls) != 1 || len(fake.Requests()) != 3 {
		t.Fatalf("改址后应由新服务收到一次请求，实际 %d 次", len(movedCalls))
	}
	var movedPayload struct{ Model string }
	if err := json.Unmarshal(movedCalls[0].Body, &movedPayload); err != nil || movedPayload.Model != model.GetModelId() {
		t.Fatalf("改址后的请求未沿用同一模型：%s，%v", movedCalls[0].Body, err)
	}
	for _, example := range []struct {
		body         []byte
		wantThinking bool
	}{
		{calls[1].Body, true}, {calls[2].Body, false}, {movedCalls[0].Body, false},
	} {
		var payload struct {
			Messages []struct {
				Role    string
				Content []struct{ Type, Text, Thinking, Signature string }
			}
		}
		if err := json.Unmarshal(example.body, &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Messages) != 3 || payload.Messages[1].Role != "assistant" {
			t.Fatalf("缺少历史 assistant 消息：%s", example.body)
		}
		blocks := payload.Messages[1].Content
		if example.wantThinking {
			if len(blocks) != 2 || blocks[0].Type != "thinking" ||
				blocks[0].Thinking != "精确的思考内容 " || blocks[0].Signature != "opaque/+abc==" {
				t.Fatalf("同一模型的思考和签名未原样回传：%s", example.body)
			}
		} else if len(blocks) != 1 || strings.Contains(string(example.body), "opaque/+abc==") ||
			strings.Contains(string(example.body), "精确的思考内容") {
			t.Fatalf("切换模型或更改服务地址后仍发送旧思考或签名：%s", example.body)
		}
		if blocks[len(blocks)-1].Text != "首轮回答" {
			t.Fatalf("历史回答未发给模型：%s", example.body)
		}
	}
}

func anthropicQuestion(text string) *commonv1.ConversationItem {
	return &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
		Role:    commonv1.MessageRole_MESSAGE_ROLE_USER,
		Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}},
	}}}
}

func chatAnthropicModel(t *testing.T, ctx context.Context, client modelsv1.ModelServiceClient, request *modelsv1.ChatRequest) []*commonv1.ConversationItem {
	t.Helper()
	stream, err := client.Chat(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	var items []*commonv1.ConversationItem
	for {
		message, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if item := message.GetEvent().GetItemCompleted(); item != nil {
			items = append(items, item)
		}
		if result := message.GetEvent().GetRunFinished(); result != nil {
			if result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
				t.Fatalf("模型请求失败：%v", result)
			}
			return items
		}
	}
}
