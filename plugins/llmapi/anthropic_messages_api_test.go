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

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/internal/fakemodel"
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
	if len(events) != 10 {
		t.Fatalf("条目生命周期错误：%v", events)
	}
	thinking, answer := events[3].GetItemCompleted(), events[7].GetItemCompleted()
	if events[0].GetItemStarted().GetThinking() == nil ||
		events[1].GetItemDelta().GetThinking() != "先核对" || events[2].GetItemDelta().GetThinking() != "再计算" ||
		events[1].GetItemDelta().GetItemId() != thinking.GetId() || events[0].GetItemStarted().GetId() != thinking.GetId() ||
		thinking.GetThinking().GetText() != "先核对再计算" || len(thinking.GetProviderData().GetData()) == 0 ||
		thinking.GetStatus() != commonv1.ItemStatus_ITEM_STATUS_COMPLETED {
		t.Fatalf("思考流或专有数据错误：%v", events)
	}
	if events[4].GetItemStarted().GetId() != answer.GetId() || events[5].GetItemDelta().GetText() != "答" ||
		events[6].GetItemDelta().GetText() != "案" || answer.GetMessage().GetContent()[0].GetText().GetText() != "答案" ||
		answer.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT {
		t.Fatalf("文本流或输出上限状态错误：%v", events)
	}
	usage, finish := events[8].GetUsage(), events[9].GetRunFinished()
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
				return anthropicTestSSE(`{"type":"message_start"}`, `{"type":"message_stop"}`), nil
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
			return anthropicTestSSE(`{"type":"message_start"}`, `{"type":"message_stop"}`), nil
		})
		runAnthropicTestChat(t, client, request)
	}
}

func TestAnthropicIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		client := &http.Client{Transport: testTransport(func(request *http.Request) (*http.Response, error) {
			reader, writer := io.Pipe()
			go func() {
				<-request.Context().Done()
				_ = writer.CloseWithError(request.Context().Err())
			}()
			go func() {
				<-time.After(120 * time.Second)
				_, _ = io.WriteString(writer, "data: {\"type\":\"message_start\"}\n\n")
				<-time.After(120 * time.Second)
				_, _ = io.WriteString(writer, "data: {\"type\":\"ping\"}\n\n")
			}()
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
		})}
		events := runAnthropicTestChat(t, client, anthropicTestRequest("http://model.test"))
		if elapsed := time.Since(start); elapsed != 420*time.Second || events[len(events)-1].GetRunFinished().GetError().GetCode() != "MODEL_TIMEOUT" {
			t.Fatalf("空闲时限错误：%v，%v", elapsed, events)
		}
	})
}

func anthropicTestSSE(events ...string) *http.Response {
	var stream strings.Builder
	for _, event := range events {
		fmt.Fprintf(&stream, "data: %s\n\n", event)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(stream.String()))}
}
