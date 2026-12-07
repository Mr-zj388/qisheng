package llmapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

func TestGeminiChatThinkingConfig(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{Responses: slices.Repeat([]fakemodel.Response{{FinishReason: "stop"}}, 8)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	defer server.Close()
	adapter, credentials := geminiTestProvider(server)
	for i, tc := range []struct {
		modelID string
		level   string
		wire    string
		budget  int
	}{
		{"gemini-4-hydrogen", "", "", 0},
		{"gemini-3-flash-preview", "minimal", "MINIMAL", 0},
		{"gemini-3.1-pro-preview", "low", "LOW", 0},
		{"gemini-4-hydrogen", "medium", "MEDIUM", 0},
		{"gemini-4-hydrogen", "high", "HIGH", 0},
		{"gemini-2.5-flash-lite", "minimal", "", 512},
		{"gemini-2.5-flash", "medium", "", 8192},
		{"gemini-2.5-pro", "high", "", 32768},
	} {
		result := geminiTestChat(t, adapter, credentials, tc.modelID, tc.level)
		if result.finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED ||
			result.finished.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
			t.Fatalf("Gemini 请求失败：%v", result.finished)
		}
		record := fake.Requests()[i]
		if record.Path != "/v1beta/models/"+tc.modelID+":streamGenerateContent?alt=sse" ||
			record.Header.Get("X-Goog-Api-Key") != "gemini-test-key" || record.Header.Get("Authorization") != "" {
			t.Fatalf("Gemini 请求路径或认证头不正确：%v", record)
		}
		var body struct {
			SystemInstruction struct {
				Parts []struct{ Text string }
			}
			GenerationConfig struct {
				MaxOutputTokens int
				ThinkingConfig  *struct {
					IncludeThoughts bool
					ThinkingLevel   string
					ThinkingBudget  int
				}
			}
		}
		if err := json.Unmarshal(record.Body, &body); err != nil {
			t.Fatal(err)
		}
		config := body.GenerationConfig
		if config.MaxOutputTokens != 4096 || len(body.SystemInstruction.Parts) != 1 ||
			body.SystemInstruction.Parts[0].Text != "请用中文回答" {
			t.Fatalf("输出上限或系统提示不正确：%s", record.Body)
		}
		thinking := config.ThinkingConfig
		if tc.level == "" {
			if thinking != nil {
				t.Fatalf("未选择档位时发出了 thinkingConfig：%s", record.Body)
			}
		} else if thinking == nil || !thinking.IncludeThoughts || thinking.ThinkingLevel != tc.wire || thinking.ThinkingBudget != tc.budget {
			t.Fatalf("Gemini 思考档位映射错误：%s", record.Body)
		}
	}
	for _, invalid := range []string{"xhigh", "off", "HIGH"} {
		if result := geminiTestChat(t, adapter, credentials, "gemini-4-hydrogen", invalid); result.finished.GetError().GetCode() != "MODEL_INVALID_REQUEST" {
			t.Fatalf("接受了不支持的思考档位 %s：%v", invalid, result.finished)
		}
	}
	if len(fake.Requests()) != 8 {
		t.Fatal("无效档位到达了上游")
	}
}

func TestGeminiChatFailureCodes(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusBadRequest}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusUnauthorized}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusTooManyRequests, RetryAfter: "7"}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultQuotaExceeded}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusServiceUnavailable}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultOverloaded}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	defer server.Close()
	adapter, credentials := geminiTestProvider(server)
	for _, want := range []struct {
		code       string
		retryable  bool
		retryAfter int64
	}{
		{"MODEL_INVALID_REQUEST", false, 0},
		{"MODEL_AUTH_FAILED", false, 0},
		{"MODEL_RATE_LIMITED", true, 7000},
		{"MODEL_QUOTA_EXCEEDED", false, 0},
		{"MODEL_SERVER_ERROR", true, 0},
		{"MODEL_CONTEXT_OVERFLOW", false, 0},
		{"MODEL_SERVER_ERROR", true, 0},
	} {
		result := geminiTestChat(t, adapter, credentials, "gemini-4-hydrogen", "low")
		failure := result.finished.GetError()
		if result.finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_FAILED ||
			failure.GetCode() != want.code || failure.GetRetryable() != want.retryable ||
			failure.GetRetryAfterMs() != want.retryAfter || failure.GetHasOutput() {
			t.Fatalf("期望 %v，得到 %v", want, result.finished)
		}
	}
}

func TestGeminiListModelsAndTestConnection(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1beta/models" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Goog-Api-Key") != "gemini-test-key" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":400,"status":"INVALID_ARGUMENT","details":[{"reason":"API_KEY_INVALID"}]}}`))
			return
		}
		page := `{"models":[
			{"name":"models/embedding","supportedGenerationMethods":["embedContent"]},
			{"name":"models/gemini-demo","displayName":"Gemini Demo","supportedGenerationMethods":["generateContent"]}
		],"nextPageToken":"next+page/="}`
		if token := r.URL.Query().Get("pageToken"); token == "next+page/=" {
			page = `{"models":[
				{"name":"models/gemini-demo","supportedGenerationMethods":["generateContent"]},
				{"name":"models/gemini-next","supportedGenerationMethods":["countTokens","generateContent"]}
			]}`
		} else if token != "" {
			http.Error(w, "错误的分页令牌", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(page))
	}))
	defer server.Close()

	adapter, credentials := geminiTestProvider(server)
	result, err := adapter.ListRemoteModels(t.Context(), &modelsv1.ListRemoteModelsRequest{Provider: credentials})
	if err != nil || result.GetError() != nil || len(result.GetModels()) != 2 {
		t.Fatalf("Gemini 模型列表错误：%v，%v", result, err)
	}
	first, second := result.GetModels()[0], result.GetModels()[1]
	if first.GetRef().GetModelId() != "gemini-demo" || first.GetName() != "Gemini Demo" ||
		second.GetRef().GetModelId() != "gemini-next" || second.GetName() != "gemini-next" {
		t.Fatalf("Gemini 模型筛选或显示名称错误：%v", result)
	}
	for _, tc := range []struct{ key, want string }{{"gemini-test-key", ""}, {"invalid-key", "MODEL_AUTH_FAILED"}} {
		credentials.ApiKey = tc.key
		result, err := adapter.TestConnection(t.Context(), &modelsv1.TestConnectionRequest{Provider: credentials})
		if err != nil || result.GetError().GetCode() != tc.want {
			t.Fatalf("Gemini 连接诊断不符：%v，%v", result, err)
		}
	}
}

func TestGeminiStreamUnexpectedEOFAndInlineError(t *testing.T) {
	const thought = `{"candidates":[{"content":{"parts":[{"thought":true,"text":"思考"}]}}]}`
	for _, tc := range []struct{ frame, code string }{
		{"", "MODEL_TRANSPORT_ERROR"},
		{`{"error":{"code":429,"status":"RESOURCE_EXHAUSTED"}}`, "MODEL_RATE_LIMITED"},
		{`{"error":{"code":500,"status":"INTERNAL","message":"The input token count (5000) exceeds the maximum number of tokens allowed (4096)."}}`, "MODEL_CONTEXT_OVERFLOW"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + thought + "\n\n"))
			if tc.frame != "" {
				_, _ = w.Write([]byte("data: " + tc.frame + "\n\n"))
			}
		}))
		adapter, credentials := geminiTestProvider(server)
		result := geminiTestChat(t, adapter, credentials, "gemini-4-hydrogen", "high")
		server.Close()
		if failure := result.finished.GetError(); failure.GetCode() != tc.code || !failure.GetHasOutput() ||
			!slices.ContainsFunc(result.events, func(event *commonv1.RunEvent) bool {
				return event.GetItemDelta().GetThinking() == "思考"
			}) || slices.ContainsFunc(result.events, func(event *commonv1.RunEvent) bool {
			return event.GetItemCompleted() != nil
		}) {
			t.Fatalf("异常流没有保留增量或错误分类不正确：%v", result.events)
		}
	}
}

func TestGeminiSignatureOnlyThinkingLifecycle(t *testing.T) {
	const part = `{"candidates":[{"content":{"parts":[{"thought":true,"thoughtSignature":"AQI="}]}}]}`
	for _, tc := range []struct {
		name string
		tail string
		ok   bool
	}{
		{"正常收尾", "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\n", true},
		{"缺少结束原因", "", false},
		{"结束原因后收到超限事件", "data: {\"candidates\":[{\"finishReason\":\"STOP\"}]}\n\ndata:" + strings.Repeat(" ", 600_000) + "\ndata:" + strings.Repeat(" ", 600_000) + "\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+part+"\n\n"+tc.tail)
			}))
			defer server.Close()
			adapter, credentials := geminiTestProvider(server)
			result := geminiTestChat(t, adapter, credentials, "gemini-4-hydrogen", "high")
			if len(result.events) < 3 || result.events[0].GetItemStarted().GetThinking() == nil ||
				result.events[1].GetItemDelta().GetItemId() != result.events[0].GetItemStarted().GetId() ||
				len(result.events[1].GetItemDelta().GetProviderDataDelta()) == 0 {
				t.Fatalf("只有签名的思考应先发开始事件，再发送签名增量：%v", result.events)
			}
			if !tc.ok {
				failure := result.finished.GetError()
				if len(result.events) != 3 || failure.GetCode() != "MODEL_TRANSPORT_ERROR" || !failure.GetHasOutput() {
					t.Fatalf("异常结束时应报告已有输出且不提交签名：%v", result.events)
				}
				return
			}
			started := result.events[0].GetItemStarted()
			completed := result.events[2].GetItemCompleted()
			if len(result.events) != 4 || completed.GetId() != started.GetId() || completed.GetThinking() == nil ||
				completed.GetThinking().GetText() != "" || len(completed.GetProviderData().GetData()) == 0 ||
				result.finished.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
				t.Fatalf("只有签名的思考条目未按生命周期完成：%v", result.events)
			}
		})
	}
}

func TestGeminiStreamFinishReasons(t *testing.T) {
	for _, tc := range []struct {
		reason     string
		finish     commonv1.FinishReason
		incomplete commonv1.IncompleteReason
		code       string
		retryable  bool
	}{
		{"STOP", commonv1.FinishReason_FINISH_REASON_STOP, commonv1.IncompleteReason_INCOMPLETE_REASON_UNSPECIFIED, "", false},
		{"MAX_TOKENS", commonv1.FinishReason_FINISH_REASON_LENGTH, commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT, "", false},
		{"CONTINUATION", commonv1.FinishReason_FINISH_REASON_LENGTH, commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT, "", false},
		{"MISSING_THOUGHT_SIGNATURE", commonv1.FinishReason_FINISH_REASON_OTHER, commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR, "MODEL_INVALID_REQUEST", false},
		{"MALFORMED_RESPONSE", commonv1.FinishReason_FINISH_REASON_OTHER, commonv1.IncompleteReason_INCOMPLETE_REASON_UNSPECIFIED, "MODEL_SERVER_ERROR", true},
		{"UNEXPECTED_TOOL_CALL", commonv1.FinishReason_FINISH_REASON_TOOL_CALLS, commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR, "MODEL_INVALID_REQUEST", false},
		{"ESCALATION", commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER, commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER, "MODEL_INVALID_REQUEST", false},
		{"PUP_LIMITED_DISABLED", commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER, commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER, "MODEL_INVALID_REQUEST", false},
		{"OTHER", commonv1.FinishReason_FINISH_REASON_OTHER, commonv1.IncompleteReason_INCOMPLETE_REASON_UNSPECIFIED, "MODEL_SERVER_ERROR", true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{{
				Chunks: []fakemodel.Chunk{
					{Reasoning: "思考", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"AQI="`)}},
					{Text: "回答", Fields: map[string]json.RawMessage{"thoughtSignature": json.RawMessage(`"AwQ="`)}},
				},
				FinishReason: tc.reason,
			}}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(fake)
			defer server.Close()
			adapter, credentials := geminiTestProvider(server)
			result := geminiTestChat(t, adapter, credentials, "gemini-4-hydrogen", "high")
			wantRun := commonv1.RunStatus_RUN_STATUS_COMPLETED
			if tc.code != "" {
				wantRun = commonv1.RunStatus_RUN_STATUS_FAILED
			}
			failure := result.finished.GetError()
			if result.finished.GetStatus() != wantRun || result.finished.GetFinishReason() != tc.finish ||
				failure.GetCode() != tc.code || failure.GetRetryable() != tc.retryable || (tc.code != "" && !failure.GetHasOutput()) {
				t.Fatalf("Gemini 结束原因 %s 的终态错误：%v", tc.reason, result.finished)
			}
			wantItem := commonv1.ItemStatus_ITEM_STATUS_COMPLETED
			if tc.incomplete != commonv1.IncompleteReason_INCOMPLETE_REASON_UNSPECIFIED {
				wantItem = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE
			}
			items := 0
			for _, event := range result.events {
				item := event.GetItemCompleted()
				if item == nil {
					continue
				}
				items++
				if item.GetStatus() != wantItem || item.GetIncompleteReason() != tc.incomplete ||
					(item.GetProviderData() != nil) != (wantItem == commonv1.ItemStatus_ITEM_STATUS_COMPLETED) {
					t.Fatalf("Gemini 结束原因 %s 的条目状态或签名错误：%v", tc.reason, item)
				}
			}
			wantItems := 2
			if tc.retryable {
				wantItems = 0
			}
			if items != wantItems || len(fake.Requests()) != 1 {
				t.Fatalf("期望 %d 个完成事件及一次请求，得到 %d 个完成事件、%d 次请求", wantItems, items, len(fake.Requests()))
			}
		})
	}
}

func TestGeminiErrorBodyTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		client := &http.Client{Transport: testTransport(func(request *http.Request) (*http.Response, error) {
			reader, writer := io.Pipe()
			go func() {
				if _, err := io.WriteString(writer, `{"error":{"code":400,`); err == nil {
					<-request.Context().Done()
				}
				_ = writer.CloseWithError(request.Context().Err())
			}()
			return &http.Response{StatusCode: http.StatusBadRequest, Body: reader}, nil
		})}
		credentials := &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{
			BaseUrl: "http://model.test/v1beta", Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI,
		}}
		result := geminiTestChat(t, &handler{client: client}, credentials, "gemini-4-hydrogen", "")
		failure := result.finished.GetError()
		if time.Since(start) != 300*time.Second || failure.GetCode() != "MODEL_TIMEOUT" || !failure.GetRetryable() || failure.GetHasOutput() {
			t.Fatalf("HTTP 400 的响应正文停滞 300 秒应归为可重试超时，实际为 %v，耗时 %v", failure, time.Since(start))
		}
	})
}

func TestGeminiMalformedErrorBodyFallsBackToHTTPStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"status":"UNAUTHENTICATED"}}尾部不是 JSON`)
	}))
	defer server.Close()
	adapter, credentials := geminiTestProvider(server)
	result := geminiTestChat(t, adapter, credentials, "gemini-4-hydrogen", "")
	if failure := result.finished.GetError(); failure.GetCode() != "MODEL_INVALID_REQUEST" || failure.GetRetryable() {
		t.Fatalf("完整的非 JSON 错误正文应按 HTTP 400 分类：%v", failure)
	}
}

func geminiTestProvider(server *httptest.Server) (*handler, *modelsv1.ProviderCredentials) {
	return &handler{client: server.Client()}, &modelsv1.ProviderCredentials{
		Config: &modelsv1.ProviderConfig{BaseUrl: server.URL + "/v1beta", Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI},
		ApiKey: "gemini-test-key",
	}
}

func geminiTestChat(t *testing.T, adapter *handler, credentials *modelsv1.ProviderCredentials, modelID, level string) *testProviderStream {
	t.Helper()
	stream := &testProviderStream{ctx: t.Context()}
	request := &modelsv1.ProviderChatRequest{Provider: credentials, Chat: &modelsv1.ChatRequest{
		Model: &commonv1.ModelRef{ModelId: modelID}, ThinkingLevel: level, SystemPrompt: "请用中文回答", MaxOutputTokens: 4096,
	}}
	if err := adapter.Chat(request, stream); err != nil {
		t.Fatal(err)
	}
	if stream.finished == nil {
		t.Fatal("缺少流式终态")
	}
	return stream
}
