package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/structpb"
)

type anthropicTestStream struct {
	grpc.ServerStream
	ctx    context.Context
	events []*commonv1.RunEvent
}

func (s *anthropicTestStream) Context() context.Context { return s.ctx }

func (s *anthropicTestStream) Send(response *modelsv1.ProviderChatResponse) error {
	s.events = append(s.events, response.GetEvent())
	return nil
}

func anthropicTestRequest(baseURL string) *modelsv1.ProviderChatRequest {
	return &modelsv1.ProviderChatRequest{
		Provider: &modelsv1.ProviderCredentials{
			Config: &modelsv1.ProviderConfig{
				Id: "test", BaseUrl: baseURL, Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES,
				Headers: map[string]string{"X-Route": "test"},
			}, ApiKey: "anthropic-test-key",
		},
		Chat: &modelsv1.ChatRequest{
			Model:        &commonv1.ModelRef{ProviderId: "test", ModelId: "demo"},
			SystemPrompt: "按步骤回答", MaxOutputTokens: 5000,
			Items: []*commonv1.ConversationItem{{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
				Role:    commonv1.MessageRole_MESSAGE_ROLE_USER,
				Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: "你好"}}}},
			}}}},
		},
	}
}

func runAnthropicTestChat(t *testing.T, client *http.Client, request *modelsv1.ProviderChatRequest) []*commonv1.RunEvent {
	t.Helper()
	stream := &anthropicTestStream{ctx: t.Context()}
	if err := (&handler{client: client}).Chat(request, stream); err != nil {
		t.Fatal(err)
	}
	if len(stream.events) == 0 || stream.events[len(stream.events)-1].GetRunFinished() == nil {
		t.Fatalf("模型流缺少终态：%v", stream.events)
	}
	return stream.events
}

func TestAnthropicMessagesStreamAndThinkingBudget(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{{
		Chunks: []fakemodel.Chunk{
			{Reasoning: "先核对"}, {Reasoning: "再计算", Signature: "sig-"},
			{Signature: "opaque=="}, {Text: "答"}, {Text: "案"},
		}, Usage: &fakemodel.Usage{InputTokens: 16, OutputTokens: 5}, FinishReason: "length",
	}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	defer server.Close()
	request := anthropicTestRequest(server.URL)
	request.Chat.ThinkingLevel = "medium"
	events := runAnthropicTestChat(t, server.Client(), request)
	if len(events) != 13 {
		t.Fatalf("条目生命周期错误：%v", events)
	}
	thinking, answer := events[9].GetItemCompleted(), events[10].GetItemCompleted()
	if events[0].GetItemStarted().GetThinking() == nil ||
		events[1].GetItemDelta().GetThinking() != "先核对" || events[2].GetItemDelta().GetThinking() != "再计算" ||
		events[1].GetItemDelta().GetItemId() != thinking.GetId() || events[0].GetItemStarted().GetId() != thinking.GetId() ||
		thinking.GetThinking().GetText() != "先核对再计算" || len(thinking.GetProviderData().GetData()) == 0 ||
		thinking.GetStatus() != commonv1.ItemStatus_ITEM_STATUS_COMPLETED {
		t.Fatalf("思考流或专有数据错误：%v", events)
	}
	for _, event := range events[3:6] {
		delta := event.GetItemDelta()
		if delta.GetItemId() != thinking.GetId() || len(delta.GetProviderDataDelta()) == 0 {
			t.Fatalf("签名增量未关联到开始的思考条目：%v", event)
		}
	}
	if events[6].GetItemStarted().GetId() != answer.GetId() || events[7].GetItemDelta().GetText() != "答" ||
		events[8].GetItemDelta().GetText() != "案" || answer.GetMessage().GetContent()[0].GetText().GetText() != "答案" ||
		answer.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT {
		t.Fatalf("文本流或输出上限状态错误：%v", events)
	}
	usage, finish := events[11].GetUsage(), events[12].GetRunFinished()
	if usage.GetInputTokens() != 16 || usage.GetOutputTokens() != 5 || usage.GetTotalTokens() != 21 ||
		finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_LENGTH {
		t.Fatalf("用量或结束原因错误：%v，%v", usage, finish)
	}
	call := fake.Requests()[0]
	if call.Method != http.MethodPost || call.Path != "/v1/messages" || call.Header.Get("x-api-key") != "anthropic-test-key" ||
		call.Header.Get("anthropic-version") != "2026-10-21" || call.Header.Get("Authorization") != "" || call.Header.Get("X-Route") != "test" ||
		call.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("Messages 请求错误：%v", call)
	}
	var payload map[string]any
	if err := json.Unmarshal(call.Body, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["model"] != "demo" || payload["system"] != "按步骤回答" || payload["max_tokens"] != float64(5000) ||
		payload["stream"] != true || !strings.Contains(string(call.Body), `"thinking":{"type":"enabled","budget_tokens":3976}`) ||
		!strings.Contains(string(call.Body), `"messages":[{"role":"user","content":[{"type":"text","text":"你好"}]}]`) {
		t.Fatalf("Messages 请求体错误：%s", call.Body)
	}
}

func TestAnthropicMessageErrors(t *testing.T) {
	for _, example := range []struct {
		name              string
		fault             fakemodel.Fault
		code              string
		retryMS           int64
		output, retryable bool
	}{
		{"流内过载", fakemodel.Fault{Kind: fakemodel.FaultOverloaded, AfterChunks: 1}, "MODEL_SERVER_ERROR", 0, true, true},
		{"HTTP 529", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 529}, "MODEL_SERVER_ERROR", 0, false, true},
		{"HTTP 401", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 401}, "MODEL_AUTH_FAILED", 0, false, false},
		{"HTTP 429", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429, RetryAfter: "3"}, "MODEL_RATE_LIMITED", 3000, false, true},
		{"上下文超长", fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}, "MODEL_CONTEXT_OVERFLOW", 0, false, false},
		{"额度用尽", fakemodel.Fault{Kind: fakemodel.FaultQuotaExceeded}, "MODEL_QUOTA_EXCEEDED", 0, false, false},
		{"断流", fakemodel.Fault{Kind: fakemodel.FaultDisconnect, AfterChunks: 1}, "MODEL_TRANSPORT_ERROR", 0, true, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{{
				Chunks: []fakemodel.Chunk{{Reasoning: "部分思考"}}, Fault: &example.fault,
			}}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewServer(fake)
			defer server.Close()
			events := runAnthropicTestChat(t, server.Client(), anthropicTestRequest(server.URL))
			failure := events[len(events)-1].GetRunFinished().GetError()
			if failure.GetCode() != example.code || failure.GetRetryAfterMs() != example.retryMS ||
				failure.GetHasOutput() != example.output || failure.GetRetryable() != example.retryable {
				t.Fatalf("错误分类不正确：%v", failure)
			}
			for _, event := range events {
				if event.GetItemCompleted() != nil || event.GetUsage() != nil {
					t.Fatalf("故障后的未完成内容被标成完成：%v", events)
				}
			}
		})
	}
}

func TestAnthropicClassifiesVendorErrors(t *testing.T) {
	for _, example := range []struct {
		name, body, code string
		status           int
	}{
		{"Kimi 输入超长", `{"type":"error","error":{"type":"invalid_request_error","message":"Input token length too long"}}`, "MODEL_CONTEXT_OVERFLOW", http.StatusBadRequest},
		{"Anthropic HTTP 超时", `{"type":"error","error":{"type":"timeout_error","message":"上游超时详情"}}`, "MODEL_TIMEOUT", http.StatusInternalServerError},
		{"Anthropic SSE 超时", `{"type":"error","error":{"type":"timeout_error","message":"上游超时详情"}}`, "MODEL_TIMEOUT", http.StatusOK},
	} {
		t.Run(example.name, func(t *testing.T) {
			client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				if example.status == http.StatusOK {
					return anthropicTestSSE(`{"type":"message_start"}`, example.body), nil
				}
				return &http.Response{
					StatusCode: example.status, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(example.body)),
				}, nil
			})}
			events := runAnthropicTestChat(t, client, anthropicTestRequest("http://model.test"))
			failure := events[len(events)-1].GetRunFinished().GetError()
			if failure.GetCode() != example.code || failure.GetRetryable() != (example.code == "MODEL_TIMEOUT") ||
				strings.Contains(failure.GetMessage(), "上游超时详情") || strings.Contains(failure.GetMessage(), "Input token length too long") {
				t.Fatalf("厂商错误分类或提示错误：%v", failure)
			}
		})
	}
}

func TestAnthropicModelListAndConnection(t *testing.T) {
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" || r.Header.Get("anthropic-version") != "2026-10-21" {
			http.Error(w, "错误的模型列表请求", http.StatusBadRequest)
			return
		}
		if r.Header.Get("x-api-key") != "anthropic-test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"secret"}}`)
			return
		}
		switch r.URL.RawQuery {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":"first/+","display_name":"第一个模型"}],"has_more":true,"last_id":"first/+"}`)
		case "after_id=first%2F%2B":
			_, _ = io.WriteString(w, `{"data":[{"id":"first/+"},{"id":"second"},{"id":"bad id"}],"has_more":false}`)
		default:
			http.Error(w, "错误的分页游标", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	client := server.Client()
	transport := client.Transport
	client.Transport = testTransport(func(request *http.Request) (*http.Response, error) {
		requests = append(requests, request.URL.RawQuery)
		return transport.RoundTrip(request)
	})
	target := &handler{client: client}
	provider := anthropicTestRequest(server.URL).GetProvider()
	ctx := t.Context()
	result, err := target.ListRemoteModels(ctx, &modelsv1.ListRemoteModelsRequest{Provider: provider})
	if err != nil || result.GetError() != nil || len(result.GetModels()) != 2 ||
		result.GetModels()[0].GetName() != "第一个模型" || result.GetModels()[1].GetRef().GetModelId() != "second" {
		t.Fatalf("模型分页、去重或名称解析错误：%v，%v", result, err)
	}
	probe := &modelsv1.TestConnectionRequest{Provider: provider}
	status, err := target.TestConnection(ctx, probe)
	if err != nil || status.GetError() != nil || len(requests) != 3 || requests[2] != "" {
		t.Fatalf("连接探测未只读取第一页：%v，%v，%v", status, err, requests)
	}
	provider.ApiKey = "wrong"
	status, err = target.TestConnection(ctx, probe)
	if err != nil || status.GetError().GetCode() != "MODEL_AUTH_FAILED" || strings.Contains(status.String(), "secret") {
		t.Fatalf("连接探测未正确报告认证错误：%v，%v", status, err)
	}
}

func TestAnthropicDiscoveryUsesOfficialEndpoints(t *testing.T) {
	for _, example := range []struct{ base, modelsURL string }{
		{"https://api.moonshot.cn/anthropic", "https://api.moonshot.cn/v1/models"},
		{"https://api.moonshot.ai/anthropic", "https://api.moonshot.ai/v1/models"},
		{"https://api.deepseek.com/anthropic", "https://api.deepseek.com/models"},
		{"https://open.bigmodel.cn/api/anthropic", "https://open.bigmodel.cn/api/anthropic/v1/models"},
	} {
		t.Run(example.base, func(t *testing.T) {
			calls := 0
			target := &handler{client: &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
				calls++
				if req.URL.String() != example.modelsURL || req.Method != http.MethodGet ||
					req.Header.Get("Authorization") != "Bearer anthropic-test-key" {
					t.Fatalf("列表或探测请求错误：%s %s，%v", req.Method, req.URL, req.Header)
				}
				return &http.Response{
					StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"object":"list","data":[{"id":"demo"}]}`)),
				}, nil
			})}}
			provider := anthropicTestRequest(example.base).GetProvider()
			list, err := target.ListRemoteModels(t.Context(), &modelsv1.ListRemoteModelsRequest{Provider: provider})
			if err != nil || list.GetError() != nil || len(list.GetModels()) != 1 || list.GetModels()[0].GetRef().GetModelId() != "demo" {
				t.Fatalf("列表读取失败：%v，%v", list, err)
			}
			probe, err := target.TestConnection(t.Context(), &modelsv1.TestConnectionRequest{Provider: provider})
			if err != nil || probe.GetError() != nil || calls != 2 {
				t.Fatalf("连接测试失败：%v，%v，请求次数 %d", probe, err, calls)
			}
		})
	}
}

func TestAnthropicZhipuAuthFailureInSuccessStatus(t *testing.T) {
	request := anthropicTestRequest("https://open.bigmodel.cn/api/anthropic")
	request.Provider.ApiKey = ""
	client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		if req.Header.Get("Authorization") != "" || req.Header.Get("x-api-key") != "" {
			t.Fatalf("未配置的 API Key 被意外发送：%v", req.Header)
		}
		return &http.Response{
			StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json;charset=UTF-8"}},
			Body: io.NopCloser(strings.NewReader(`{"code":1001,"msg":"Header中未收到Authorization参数，无法进行身份验证。","success":false}`)),
		}, nil
	})}
	assertAuthFailure := func(failure *commonv1.RunError, err error) {
		t.Helper()
		if err != nil || failure.GetCode() != "MODEL_AUTH_FAILED" || failure.GetRetryable() || strings.Contains(failure.GetMessage(), "Header") {
			t.Fatalf("HTTP 200 的认证失败未按契约报告：%v，%v", failure, err)
		}
	}
	target := &handler{client: client}
	events := runAnthropicTestChat(t, client, request)
	assertAuthFailure(events[len(events)-1].GetRunFinished().GetError(), nil)
	list, err := target.ListRemoteModels(t.Context(), &modelsv1.ListRemoteModelsRequest{Provider: request.Provider})
	assertAuthFailure(list.GetError(), err)
	probe, err := target.TestConnection(t.Context(), &modelsv1.TestConnectionRequest{Provider: request.Provider})
	assertAuthFailure(probe.GetError(), err)
}

func TestAnthropicMessageStopRequiresReason(t *testing.T) {
	for _, example := range []struct {
		name, frame string
		wantFinish  commonv1.FinishReason
	}{
		{"没有 message_delta", "", commonv1.FinishReason_FINISH_REASON_UNSPECIFIED},
		{"有用量但没有结束原因", `{"type":"message_delta","delta":{"stop_reason":null},"usage":{"output_tokens":1}}`, commonv1.FinishReason_FINISH_REASON_UNSPECIFIED},
		{"新结束原因", `{"type":"message_delta","delta":{"stop_reason":"future_reason"}}`, commonv1.FinishReason_FINISH_REASON_OTHER},
	} {
		t.Run(example.name, func(t *testing.T) {
			client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
				_ = req.Body.Close()
				frames := []string{
					`{"type":"message_start"}`,
					`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`,
					`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"只含签名"}}`,
					`{"type":"content_block_stop","index":0}`,
					`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"半截输出"}}`,
					`{"type":"content_block_stop","index":1}`,
				}
				if example.frame != "" {
					frames = append(frames, example.frame)
				}
				return anthropicTestSSE(append(frames, `{"type":"message_stop"}`)...), nil
			})}
			events := runAnthropicTestChat(t, client, anthropicTestRequest("http://model.test"))
			start, signature := events[0].GetItemStarted(), events[1].GetItemDelta()
			if start.GetThinking() == nil || start.GetId() != signature.GetItemId() || len(signature.GetProviderDataDelta()) == 0 {
				t.Fatalf("只有签名的思考条目应先发开始事件：%v", events)
			}
			result := events[len(events)-1].GetRunFinished()
			if example.wantFinish != commonv1.FinishReason_FINISH_REASON_UNSPECIFIED {
				if result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED || result.GetFinishReason() != example.wantFinish {
					t.Fatalf("合法的新结束原因被拒绝：%v", result)
				}
				return
			}
			if failure := result.GetError(); failure.GetCode() != "MODEL_TRANSPORT_ERROR" || !failure.GetHasOutput() || !failure.GetRetryable() {
				t.Fatalf("缺少结束原因的流应标成可重试的断流：%v", result)
			}
			for _, event := range events {
				if event.GetItemCompleted() != nil {
					t.Fatalf("半截输出被标成完成：%v", event)
				}
			}
		})
	}
}

func TestAnthropicThinkingCompatibility(t *testing.T) {
	for _, example := range []struct {
		name, baseURL, model, thinking, expected string
		options                                  map[string]*structpb.Value
		wantAuth                                 string
	}{
		{"自适应思考", "https://api.anthropic.com", "claude-haiku-5-5", "high", `"thinking":{"type":"adaptive","display":"summarized"},"output_config":{"effort":"high"}`,
			map[string]*structpb.Value{"forceAdaptiveThinking": structpb.NewBoolValue(true)}, ""},
		{"旧模型最低预算", "https://api.anthropic.com", "claude-haiku-4-5", "minimal", `"thinking":{"type":"enabled","budget_tokens":1024}`, nil, ""},
		{"Kimi 需要 Bearer 和 effort", "https://api.moonshot.cn/anthropic", "kimi-k3.1-pro", "max", `"output_config":{"effort":"max"}`, nil, "Bearer anthropic-test-key"},
		{"智谱需要 Bearer 和 effort", "https://open.bigmodel.cn/api/anthropic", "glm-5.2", "high", `"output_config":{"effort":"high"}`, nil, "Bearer anthropic-test-key"},
		{"DeepSeek 接受 adaptive", "https://api.deepseek.com/anthropic", "deepseek-flash", "low", `"thinking":{"type":"adaptive"},"output_config":{"effort":"low"}`,
			map[string]*structpb.Value{"forceAdaptiveThinking": structpb.NewBoolValue(true)}, ""},
	} {
		t.Run(example.name, func(t *testing.T) {
			request := anthropicTestRequest(example.baseURL)
			request.Chat.Model.ModelId = example.model
			request.Chat.ThinkingLevel = example.thinking
			request.Model = &modelsv1.Model{Compatibility: &structpb.Struct{Fields: example.options}}
			client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
				defer func() { _ = req.Body.Close() }()
				body, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				if !strings.HasSuffix(string(body), example.expected+"}") || req.Header.Get("Authorization") != example.wantAuth ||
					req.Header.Get("x-api-key") != "anthropic-test-key" || req.URL.String() != example.baseURL+"/v1/messages" {
					t.Fatalf("兼容请求不正确：%s，%v，%s", req.URL, req.Header, body)
				}
				return anthropicTestSSE(`{"type":"message_start"}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`), nil
			})}
			events := runAnthropicTestChat(t, client, request)
			if events[len(events)-1].GetRunFinished().GetError() != nil {
				t.Fatalf("兼容请求失败：%v", events)
			}
		})
	}
}

func TestAnthropicEmptySignatureAndRedactedThinking(t *testing.T) {
	request := anthropicTestRequest("http://model.test")
	client := &http.Client{Transport: testTransport(func(req *http.Request) (*http.Response, error) {
		_ = req.Body.Close()
		return anthropicTestSSE(
			`{"type":"message_start","message":{"usage":{"input_tokens":3,"cache_read_input_tokens":7,"cache_creation_input_tokens":2,"output_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"encrypted/+="}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"没有签名的思考","signature":""}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
			`{"type":"future_event"}`,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":4}}`,
			`{"type":"message_stop"}`,
		), nil
	})}
	events := runAnthropicTestChat(t, client, request)
	for _, event := range events {
		if item := event.GetItemCompleted(); item != nil {
			request.Chat.Items = append(request.Chat.Items, item)
		}
	}
	if len(request.Chat.Items) != 3 {
		t.Fatalf("两个思考块没有分别完成：%v", events)
	}
	usage := events[len(events)-2].GetUsage()
	if usage.GetInputTokens() != 12 || usage.GetCachedInputTokens() != 7 || usage.GetOutputTokens() != 4 || usage.GetTotalTokens() != 16 {
		t.Fatalf("使用量未正确处理缓存读取、缓存写入和累计字段：%v", usage)
	}
	for _, allowed := range []bool{false, true} {
		request.Model = &modelsv1.Model{Compatibility: &structpb.Struct{Fields: map[string]*structpb.Value{
			"allowEmptySignature": structpb.NewBoolValue(allowed),
		}}}
		client.Transport = testTransport(func(req *http.Request) (*http.Response, error) {
			defer func() { _ = req.Body.Close() }()
			body, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			want := `{"type":"text","text":"没有签名的思考"}`
			if allowed {
				want = `{"type":"thinking","thinking":"没有签名的思考","signature":""}`
			}
			if !strings.Contains(string(body), want) || !strings.Contains(string(body), `{"type":"redacted_thinking","data":"encrypted/+="}`) {
				t.Fatalf("思考块回传不符合兼容设置：%s", body)
			}
			return anthropicTestSSE(`{"type":"message_start"}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`), nil
		})
		runAnthropicTestChat(t, client, request)
	}
}

func TestAnthropicIdleTimeout(t *testing.T) {
	const ping = "event: ping\ndata: {\"type\":\"ping\"}\n\n"
	for _, example := range []struct {
		name     string
		frames   []string
		elapsed  time.Duration
		wantCode string
	}{
		{"持续 ping 后完成", []string{ping, ping, "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n"}, 540 * time.Second, ""},
		{"最后一个 ping 后流停滞", []string{ping}, 480 * time.Second, "MODEL_TIMEOUT"},
		{"只有 SSE 注释", []string{": heartbeat\n\n"}, 300 * time.Second, "MODEL_TIMEOUT"},
	} {
		t.Run(example.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				client := &http.Client{Transport: testTransport(func(request *http.Request) (*http.Response, error) {
					reader, writer := io.Pipe()
					_ = request.Body.Close()
					go func() {
						<-request.Context().Done()
						_ = writer.CloseWithError(request.Context().Err())
					}()
					go func() {
						if _, err := io.WriteString(writer, "data: {\"type\":\"message_start\"}\n\n"); err != nil {
							return
						}
						for _, frame := range example.frames {
							select {
							case <-request.Context().Done():
								return
							case <-time.After(180 * time.Second):
							}
							if _, err := io.WriteString(writer, frame); err != nil {
								return
							}
						}
					}()
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
				})}
				events := runAnthropicTestChat(t, client, anthropicTestRequest("http://model.test"))
				result := events[len(events)-1].GetRunFinished()
				if elapsed := time.Since(start); elapsed != example.elapsed || result.GetError().GetCode() != example.wantCode {
					t.Fatalf("空闲时限错误：%v，%v", elapsed, result)
				}
			})
		})
	}
}

func anthropicTestSSE(events ...string) *http.Response {
	var stream strings.Builder
	for _, event := range events {
		fmt.Fprintf(&stream, "data: %s\n\n", event)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream.String()))}
}

func TestAnthropicThinkingToolChoice(t *testing.T) {
	for _, tc := range []struct {
		level      string
		mode       modelsv1.ToolChoiceMode
		wantChoice string
	}{
		{"enabled", modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_REQUIRED, ""},
		{"high", modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED, ""},
		{"enabled", modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_AUTO, "auto"},
		{"enabled", modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NONE, "none"},
		{"none", modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_REQUIRED, "any"},
		{"", modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED, "tool"},
	} {
		t.Run(tc.level+"/"+tc.mode.String(), func(t *testing.T) {
			req := anthropicTestRequest("https://api.anthropic.com")
			req.Chat.ThinkingLevel = tc.level
			req.Chat.Tools = []*modelsv1.ToolDefinition{{Name: "lookup"}}
			req.Chat.ToolChoice = &modelsv1.ToolChoice{Mode: tc.mode}
			if tc.mode == modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED {
				req.Chat.ToolChoice.Name = "lookup"
			}
			var sent bool
			client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				sent = true
				defer func() { _ = r.Body.Close() }()
				var body struct {
					Choice struct{ Type string } `json:"tool_choice"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					return nil, err
				}
				if tc.wantChoice == "" {
					return &http.Response{StatusCode: http.StatusBadRequest, Body: http.NoBody}, nil
				}
				if body.Choice.Type != tc.wantChoice {
					t.Errorf("工具选择应为 %s，实际 %s", tc.wantChoice, body.Choice.Type)
				}
				return anthropicTestSSE(`{"type":"message_start"}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`), nil
			})}
			events := runAnthropicTestChat(t, client, req)
			finish := events[len(events)-1].GetRunFinished()
			if tc.wantChoice == "" {
				failure := finish.GetError()
				if sent || failure.GetCode() != "MODEL_TOOL_CHOICE_INVALID" || failure.GetRetryable() || !strings.Contains(failure.GetMessage(), "思考") {
					t.Fatalf("应在出网前拒绝强制选择，已发出=%t，终态=%v", sent, finish)
				}
			} else if !sent || finish.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
				t.Fatalf("合法组合未成功发送：%v", finish)
			}
		})
	}
}

func TestAnthropicWhitespaceBlocks(t *testing.T) {
	text := func(value string) *commonv1.MessageContent {
		return &commonv1.MessageContent{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: value}}}
	}
	request := anthropicTestRequest("http://model.test")
	request.Chat.Items[0].GetMessage().Content = []*commonv1.MessageContent{text(" \t"), text("甲"), text("\n"), text("乙"), text("　")}
	request.Chat.Items = append(request.Chat.Items,
		&commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
			Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT, Content: []*commonv1.MessageContent{text("回答")},
		}}},
		&commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
			Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: []*commonv1.MessageContent{text("\n\t")},
		}}},
	)
	client := &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
		defer func() { _ = r.Body.Close() }()
		var body struct {
			Messages []struct{ Content []struct{ Text string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if len(body.Messages) != 2 {
			t.Fatalf("孤立纯空白不应单独发送：%v", body)
		}
		if len(body.Messages[0].Content) != 2 {
			t.Fatalf("合并空白时应保留两个有效文本块：%v", body.Messages[0].Content)
		}
		for i, want := range []string{" \t甲\n乙　", "回答"} {
			var got strings.Builder
			for _, block := range body.Messages[i].Content {
				if strings.TrimSpace(block.Text) == "" {
					t.Errorf("不能发送独立的纯空白块 %q", block.Text)
				}
				got.WriteString(block.Text)
			}
			if got.String() != want {
				t.Errorf("消息原文应为 %q，得到 %q", want, got.String())
			}
		}
		return anthropicTestSSE(`{"type":"message_start"}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`), nil
	})}
	events := runAnthropicTestChat(t, client, request)
	if failure := events[len(events)-1].GetRunFinished().GetError(); failure != nil {
		t.Fatal(failure)
	}
}
