//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestGeminiReplayAfterProviderAddressChange(t *testing.T) {
	reply := fakemodel.Response{Chunks: []fakemodel.Chunk{{Text: "追问的回答"}}, FinishReason: "stop"}
	fixture := newChatContract(t, []fakemodel.Response{
		{
			Chunks: []fakemodel.Chunk{
				{Reasoning: "旧端点思考", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"AQI="`)}},
				{Text: "公开回答", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"AwQ="`)}},
			},
			FinishReason: "stop",
		},
		reply, reply,
	})
	fixture.baseURL += "/v1beta"
	ref := fixture.register(t, "google", `{}`)
	question := chatContractMessage(commonv1.MessageRole_MESSAGE_ROLE_USER, "首轮提问")
	followUp := chatContractMessage(commonv1.MessageRole_MESSAGE_ROLE_USER, "继续提问")
	request := &modelsv1.ChatRequest{Model: ref, MaxOutputTokens: 128, Items: []*commonv1.ConversationItem{question}}
	_, finish, history, _ := fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP || len(history) != 2 ||
		history[0].GetThinking().GetText() != "旧端点思考" ||
		len(history[0].GetProviderData().GetData()) == 0 || len(history[1].GetProviderData().GetData()) == 0 {
		t.Fatalf("旧端点未返回思考及带签名的历史：%v，%v", finish, history)
	}
	request.Items = append(request.Items, history...)
	request.Items = append(request.Items, followUp)
	checkChat := func() {
		t.Helper()
		_, finish, _, _ := fixture.chat(t, request)
		if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
			t.Fatalf("Gemini 追问失败：%v", finish)
		}
	}
	assertRequest := func(server *fakemodel.Server, index int, contents string) {
		t.Helper()
		requests := server.Requests()
		if len(requests) != index+1 {
			t.Fatalf("假模型收到 %d 次请求，期望 %d", len(requests), index+1)
		}
		got := requests[index]
		expectedPath := "/v1beta/models/" + request.GetModel().GetModelId() + ":streamGenerateContent?alt=sse"
		var body struct{ Contents []any }
		var expected []any
		if err := json.Unmarshal([]byte(contents), &expected); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(got.Body, &body); err != nil || got.Method != http.MethodPost ||
			got.Path != expectedPath || !reflect.DeepEqual(body.Contents, expected) {
			t.Fatalf("Gemini 上游请求不符：%s %s，正文 %s，期望 contents %s，错误 %v", got.Method, got.Path, got.Body, contents, err)
		}
	}
	checkChat()
	assertRequest(fixture.server, 1, `[
		{"role":"user","parts":[{"text":"首轮提问"}]},
		{"role":"model","parts":[{"text":"旧端点思考","thought":true,"thoughtSignature":"AQI="},{"text":"公开回答","thoughtSignature":"AwQ="}]},
		{"role":"user","parts":[{"text":"继续提问"}]}
	]`)

	const visibleHistory = `[
		{"role":"user","parts":[{"text":"首轮提问"}]},
		{"role":"model","parts":[{"text":"公开回答"}]},
		{"role":"user","parts":[{"text":"继续提问"}]}
	]`
	providerPath := modelProvidersAPI + "/" + ref.GetProviderId()
	fixture.settingsCall(t, http.MethodPost, providerPath+"/models", `{"modelIds":["gemini-other"]}`, http.StatusCreated)
	request.Model = &commonv1.ModelRef{ProviderId: ref.GetProviderId(), ModelId: "gemini-other"}
	checkChat()
	assertRequest(fixture.server, 2, visibleHistory)

	newGateway, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{reply}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(newGateway)
	defer server.Close()
	fixture.settingsCall(t, http.MethodPut, providerPath, fmt.Sprintf(
		`{"name":"改址后的 Gemini","baseUrl":%q,"protocol":"MODEL_PROTOCOL_GEMINI"}`, server.URL+"/v1beta"), http.StatusOK)
	request.Model = ref
	checkChat()
	assertRequest(newGateway, 0, visibleHistory)
}

func TestConsoleGeminiPresetConversation(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()

		path := api.create()
		id := strings.TrimPrefix(path, conversationsAPI+"/")
		journal := conversationLogPath(t, dataDir, id)
		upstream := startFakeModelWithScript(t, fakemodel.Script{
			Models:       []string{"gemini-4-hydrogen"},
			SnapshotFile: journal,
			Responses: []fakemodel.Response{
				{
					Chunks: []fakemodel.Chunk{
						{Reasoning: "思考摘要", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"AQI="`)}},
						{Text: "流式", BeforeGate: "first-answer"},
						{Text: "回答", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"AwQ="`)}},
						{Fields: map[string]json.RawMessage{"text": json.RawMessage(`""`), "thoughtSignature": json.RawMessage(`"BQY="`)}},
					},
					FinishReason: "stop",
					Usage:        &fakemodel.Usage{InputTokens: 17, OutputTokens: 4, CachedInputTokens: 6, ThinkingTokens: 9},
				},
				{
					Chunks: []fakemodel.Chunk{
						{Reasoning: "断流思考", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"Bwg="`)}},
						{Text: "半段回答", BeforeGate: "disconnect-answer"},
					},
					Fault: &fakemodel.Fault{Kind: fakemodel.FaultDisconnect, AfterChunks: 2},
				},
				{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusTooManyRequests, RetryAfter: "1"}},
				{Chunks: []fakemodel.Chunk{{Text: "断流后继续会话"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{
					{Reasoning: "停止前思考", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"CQo="`)}},
					{Text: "停止前回答", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"Cww="`)}},
					{Text: "等待停止", BeforeGate: "stop-gemini-tail"},
				}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "继续完成"}}, FinishReason: "stop"},
			},
		})
		var provider modelsv1.CreateProviderResponse
		// 断流后保留失败终态以验证下一轮。输出前的限流仍按默认策略重试。
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":"google","baseUrl":%q,"apiKey":%q,"retryPolicy":{"maxAttemptsAfterOutput":0}}`, upstream+"/v1beta", conversationKey),
			http.StatusCreated, &provider)
		if provider.GetProvider().GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI ||
			provider.GetModel().GetRef().GetModelId() != "gemini-4-hydrogen" || !provider.GetHasApiKey() ||
			!slices.Equal(provider.GetModel().GetCapabilities().GetThinkingLevels(), []string{"low", "medium", "high"}) {
			t.Fatalf("Google 预设的协议、凭据或模型能力不正确：%v", &provider)
		}
		settingsPath := modelProvidersAPI + "/" + provider.GetProvider().GetId()
		var tested modelsv1.TestConnectionResponse
		api.json(http.MethodPost, settingsPath+"/test-connection", "", http.StatusOK, &tested)
		var models modelsv1.ListModelsResponse
		api.json(http.MethodPost, settingsPath+"/remote-models", "", http.StatusOK, &models)
		if tested.GetError() != nil || len(models.GetItems()) != 1 || !proto.Equal(models.GetItems()[0].GetRef(), provider.GetModel().GetRef()) {
			t.Fatalf("测试连接或远端目录错误：%v，%v", &tested, &models)
		}

		// 会话在准备日志路径时先建立，首次提问会使用现有的默认模型。
		stream := api.subscribe(path)
		defer stream.close()
		api.json(http.MethodPost, path+"/ask", `{"text":"第一问","thinkingLevel":"medium"}`, http.StatusAccepted, nil)
		if got := stream.until("item_delta").GetRun().GetItemDelta(); got.GetThinking() != "思考摘要" || got.GetText() != "" {
			t.Fatalf("思考增量不正确：%v", got)
		}
		api.releaseGate(upstream, "first-answer")
		if delta := stream.until("item_delta").GetRun().GetItemDelta(); delta.GetText() != "流式" || delta.GetThinking() != "" {
			t.Fatalf("回答增量不正确：%v", delta)
		}
		thought := stream.until("item_completed").GetRun().GetItemCompleted()
		answer := stream.until("item_completed").GetRun().GetItemCompleted()
		if thought.GetThinking().GetText() != "思考摘要" || answer.GetMessage().GetContent()[0].GetText().GetText() != "流式回答" ||
			thought.GetProviderData() != nil || answer.GetProviderData() != nil {
			t.Fatalf("SSE 完成条目缺少思考或回答，或包含提供方专有数据：%v，%v", thought, answer)
		}
		wantUsage := &commonv1.TokenUsage{InputTokens: 17, OutputTokens: 13, CachedInputTokens: 6, ThinkingTokens: 9, TotalTokens: 30}
		if got := stream.until("usage").GetRun().GetUsage(); !proto.Equal(got, wantUsage) {
			t.Fatalf("Gemini 用量错误：%v", got)
		}
		if got := stream.until("run_finished").GetRun().GetRunFinished(); got.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
			t.Fatalf("Gemini 首轮没有正常结束：%v", got)
		}

		second := api.ask(path, "第二问")
		if got := stream.until("item_delta").GetRun().GetItemDelta(); got.GetThinking() != "断流思考" {
			t.Fatalf("断流前没有收到思考增量：%v", got)
		}
		api.releaseGate(upstream, "disconnect-answer")
		waitForConversationDelta(t, stream, second, "半段回答")
		for range 2 {
			item := stream.until("item_completed").GetRun().GetItemCompleted()
			if item.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR || item.GetProviderData() != nil {
				t.Fatalf("断流条目应为未完成且不带签名：%v", item)
			}
		}
		if failure := stream.until("run_finished").GetRun().GetRunFinished().GetError(); failure.GetCode() != "MODEL_TRANSPORT_ERROR" || !failure.GetHasOutput() {
			t.Fatalf("断流未报告已输出内容：%v", failure)
		}
		third := api.ask(path, "第三问")
		retryEvent := stream.until("retry_scheduled")
		retry := retryEvent.GetRun().GetRetryScheduled()
		if retryEvent.GetRunId() != third || retry.GetAttempt() != 1 || retry.GetDelayMs() != 1000 ||
			retry.GetError().GetCode() != "MODEL_RATE_LIMITED" || retry.GetError().GetRetryAfterMs() != 1000 {
			t.Fatalf("Gemini 限流没有按 Retry-After 安排重试：%v", retryEvent)
		}
		if item := stream.until("item_completed").GetRun().GetItemCompleted(); item.GetMessage().GetContent()[0].GetText().GetText() != "断流后继续会话" {
			t.Fatalf("断流后的续聊失败：%v", item)
		}
		if result := stream.until("run_finished").GetRun().GetRunFinished(); result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("第三轮没有完成：%v", result)
		}

		assertGeminiReplay(t, api, upstream)
		var stored conversationsv1.GetConversationResponse
		api.json(http.MethodGet, path, "", http.StatusOK, &stored)
		items := stored.GetItems()
		if len(items) < 3 || !proto.Equal(items[1], thought) || !proto.Equal(items[2], answer) {
			t.Fatalf("会话 %s 的读取接口未正确返回思考和回答：%v", id, items)
		}

		assertGeminiStopAndContinue(t, api, path, upstream, stream)
	})
}

func assertGeminiReplay(t *testing.T, api conversationRequests, upstream string) {
	t.Helper()
	type part struct {
		Text             *string
		Thought          bool
		ThoughtSignature string
	}
	type content struct {
		Role  string
		Parts []part
	}
	var inputs []struct {
		Body     struct{ Contents []content }
		Snapshot *fakemodel.FileSnapshot
	}
	status, body, err := request(api.ctx, api.client, http.MethodGet, upstream+"/__fakemodel/requests?snapshot=1")
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &inputs) != nil || len(inputs) != 4 {
		t.Fatalf("无法读取 Gemini 三轮会话及其重试的请求：HTTP %d，%s，%v", status, body, err)
	}
	wantModel := []part{
		{Text: new("思考摘要"), Thought: true, ThoughtSignature: "AQI="},
		{Text: new("流式")},
		{Text: new("回答"), ThoughtSignature: "AwQ="},
		{Text: new(""), ThoughtSignature: "BQY="},
	}
	for index, question := range []string{"第一问", "第二问", "第三问", "第三问"} {
		snapshot := inputs[index].Snapshot
		if snapshot == nil || snapshot.Error != "" || !strings.Contains(snapshot.Content, question) {
			t.Fatalf("第 %d 轮进入上游时尚未记录提问：%+v", index+1, snapshot)
		}
		if index > 0 && !strings.Contains(snapshot.Content, `"providerData"`) {
			t.Fatalf("第 %d 轮进入上游时，日志缺少首轮保存的专有数据", index+1)
		}
		if index == 3 && !strings.Contains(snapshot.Content, `"retry_scheduled"`) {
			t.Fatal("限流重试到达上游前没有记入会话日志")
		}
	}
	var failedItems int
	for line := range strings.SplitSeq(strings.TrimSpace(inputs[2].Snapshot.Content), "\n") {
		var record conversationsv1.ConversationEvent
		if err := protojson.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		item := record.GetRun().GetItemCompleted()
		if item.GetIncompleteReason() == commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR {
			failedItems++
			if item.GetProviderData() != nil {
				t.Fatalf("断流条目的日志仍包含签名：%v", item)
			}
		}
	}
	if failedItems != 2 {
		t.Fatalf("断流前的两个条目应作为未完成条目写入日志，实际 %d 个", failedItems)
	}
	followUp := []part{{Text: new("第二问")}, {Text: new("第三问")}}
	for index, wantUser := range [][]part{{{Text: new("第二问")}}, followUp, followUp} {
		contents := inputs[index+1].Body.Contents
		if len(contents) != 3 || contents[0].Role != "user" || len(contents[0].Parts) != 2 ||
			contents[0].Parts[0].Text == nil || !strings.HasPrefix(*contents[0].Parts[0].Text, "当前本地日期与时区：") ||
			!reflect.DeepEqual(contents[0].Parts[1], part{Text: new("第一问")}) ||
			contents[1].Role != "model" || !reflect.DeepEqual(contents[1].Parts, wantModel) ||
			contents[2].Role != "user" || !reflect.DeepEqual(contents[2].Parts, wantUser) {
			t.Fatalf("第 %d 轮回传的 Part 顺序、签名或上下文不正确：%+v", index+2, contents)
		}
	}
}

func assertGeminiStopAndContinue(t *testing.T, api conversationRequests, path, upstream string, stream *conversationStream) {
	t.Helper()
	runID := api.ask(path, "准备停止")
	for _, text := range []string{"停止前思考", "停止前回答"} {
		event := stream.until("item_delta")
		delta := event.GetRun().GetItemDelta()
		if event.GetRunId() != runID || delta.GetThinking()+delta.GetText() != text || len(delta.GetProviderDataDelta()) != 0 {
			t.Fatalf("浏览器 SSE 应只返回可见增量：%v", delta)
		}
	}
	api.json(http.MethodPost, path+"/runs/"+runID+"/stop", "", http.StatusOK, nil)
	for range 2 {
		item := stream.until("item_completed").GetRun().GetItemCompleted()
		if item.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_USER_STOPPED || item.GetProviderData() != nil {
			t.Fatalf("浏览器 SSE 的停止快照不正确：%v", item)
		}
	}
	if got := stream.until("run_finished").GetRun().GetRunFinished(); got.GetStatus() != commonv1.RunStatus_RUN_STATUS_STOPPED {
		t.Fatalf("Gemini 会话未正确停止：%v", got)
	}
	api.continueRun(path, "")
	api.waitForAnswer(path, "继续完成")
	type content struct {
		Role  string
		Parts []any
	}
	var inputs []struct{ Contents []content }
	status, body, err := request(api.ctx, api.client, http.MethodGet, upstream+"/__fakemodel/requests")
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &inputs) != nil || len(inputs) != 6 {
		t.Fatalf("无法读取 Gemini 停止和继续的请求：HTTP %d，%s，%v", status, body, err)
	}
	contents := inputs[5].Contents
	const stoppedParts = `[{"text":"停止前思考","thought":true,"thoughtSignature":"CQo="},{"text":"停止前回答","thoughtSignature":"Cww="}]`
	var expected []any
	if err := json.Unmarshal([]byte(stoppedParts), &expected); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(contents, func(turn content) bool {
		return turn.Role == "model" && reflect.DeepEqual(turn.Parts, expected)
	}) {
		t.Fatalf("继续请求未原样回放停止前配对的文本与签名：%s", body)
	}
}
