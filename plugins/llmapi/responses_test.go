package llmapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

func TestResponsesClassifiesFailures(t *testing.T) {
	for _, tc := range []struct {
		name       string
		fault      fakemodel.Fault
		code       string
		retryable  bool
		retryAfter int64
		hasOutput  bool
	}{
		{name: "401", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 401}, code: "MODEL_AUTH_FAILED"},
		{name: "403", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 403}, code: "MODEL_AUTH_FAILED"},
		{name: "404", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 404}, code: "MODEL_NOT_FOUND"},
		{name: "429", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429, RetryAfter: "3"}, code: "MODEL_RATE_LIMITED", retryable: true, retryAfter: 3000},
		{name: "额度用尽", fault: fakemodel.Fault{Kind: fakemodel.FaultQuotaExceeded}, code: "MODEL_QUOTA_EXCEEDED"},
		{name: "502", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 502}, code: "MODEL_SERVER_ERROR", retryable: true},
		{name: "过载", fault: fakemodel.Fault{Kind: fakemodel.FaultOverloaded}, code: "MODEL_SERVER_ERROR", retryable: true},
		{name: "上下文超长", fault: fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}, code: "MODEL_CONTEXT_OVERFLOW"},
		{name: "部分输出后断流", fault: fakemodel.Fault{Kind: fakemodel.FaultDisconnect, AfterChunks: 1}, code: "MODEL_TRANSPORT_ERROR", retryable: true, hasOutput: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{{
				Chunks: []fakemodel.Chunk{{Reasoning: "已经生成的思考摘要"}}, Fault: &tc.fault,
			}}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			stream := chatResponsesAt(t, fake)
			finished := stream.finished
			failure := finished.GetError()
			if finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_FAILED || failure.GetCode() != tc.code ||
				failure.GetRetryable() != tc.retryable || failure.GetRetryAfterMs() != tc.retryAfter ||
				failure.GetHasOutput() != tc.hasOutput {
				t.Fatalf("错分 Responses 故障：%v", finished)
			}
			if tc.hasOutput && (len(stream.events) != 3 || stream.events[1].GetItemDelta().GetThinking() != "已经生成的思考摘要") {
				t.Fatalf("断流前的思考增量不正确：%v", stream.events)
			}
		})
	}
}

func TestResponsesStreamErrorEvents(t *testing.T) {
	for _, tc := range []struct{ event, code string }{
		{`{"type":"response.failed","response":{"error":{"code":"server_error","message":"上游正文"}}}`, "MODEL_SERVER_ERROR"},
		{`{"type":"response.failed","response":{"error":{"code":"invalid_prompt","message":"上游正文"}}}`, "MODEL_INVALID_REQUEST"},
		{`{"type":"error","code":"context_length_exceeded","message":"上游正文"}`, "MODEL_CONTEXT_OVERFLOW"},
		{`[DONE]`, "MODEL_TRANSPORT_ERROR"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			stream := chatResponsesAt(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+tc.event+"\n\n")
			}))
			failure := stream.finished.GetError()
			if failure.GetCode() != tc.code || strings.Contains(failure.GetMessage(), "上游正文") || failure.GetHasOutput() {
				t.Fatalf("错分 Responses 流事件：%v", stream.finished)
			}
		})
	}
}

func TestResponsesReceivesEncryptedItemWithoutSummary(t *testing.T) {
	encrypted := strings.Repeat("Ab-_", 300_000)
	fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{{
		EncryptedReasoningContent: encrypted,
	}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream := chatResponsesAt(t, fake)
	if len(stream.events) != 3 || stream.finished.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("没有接收完整的长推理条目，终态 %v，事件数 %d", stream.finished, len(stream.events))
	}
	item := stream.events[1].GetItemCompleted()
	var data struct {
		EncryptedContent string            `json:"encrypted_content"`
		Summary          []json.RawMessage `json:"summary"`
	}
	if item.GetThinking() == nil || item.GetThinking().GetText() != "" ||
		json.Unmarshal(item.GetProviderData().GetData(), &data) != nil || data.EncryptedContent != encrypted ||
		data.Summary == nil || len(data.Summary) != 0 {
		t.Fatal("无摘要的推理条目未保留完整密文和空摘要数组")
	}
}

func TestResponsesIncompleteAnswer(t *testing.T) {
	for _, tc := range []struct {
		reason     string
		finish     commonv1.FinishReason
		incomplete commonv1.IncompleteReason
	}{
		{"length", commonv1.FinishReason_FINISH_REASON_LENGTH, commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT},
		{"content_filter", commonv1.FinishReason_FINISH_REASON_CONTENT_FILTER, commonv1.IncompleteReason_INCOMPLETE_REASON_CONTENT_FILTER},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{{
				Chunks: []fakemodel.Chunk{{Text: "部分内容"}}, FinishReason: tc.reason,
			}}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			stream := chatResponsesAt(t, fake)
			if len(stream.events) != 4 || stream.finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED ||
				stream.finished.GetFinishReason() != tc.finish {
				t.Fatalf("未正确处理 Responses 未完成终态：%v", stream.events)
			}
			item := stream.events[2].GetItemCompleted()
			if item.GetStatus() != commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE || item.GetIncompleteReason() != tc.incomplete ||
				len(item.GetMessage().GetContent()) != 1 || item.GetMessage().GetContent()[0].GetText().GetText() != "部分内容" {
				t.Fatalf("未完成的回答条目不正确：%v", item)
			}
		})
	}
}

func TestResponsesOutputLimitWithoutAnswer(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{{
		Chunks: []fakemodel.Chunk{{Reasoning: "输出预算用于推理"}}, FinishReason: "length",
		EncryptedReasoningContent: "reasoning-only", Usage: &fakemodel.Usage{InputTokens: 8, OutputTokens: 16, ThinkingTokens: 16},
	}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream := chatResponsesAt(t, fake)
	finished := stream.finished
	failure := finished.GetError()
	if finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_FAILED || finished.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_LENGTH ||
		!strings.Contains(failure.GetMessage(), "提高输出上限") || !strings.Contains(failure.GetMessage(), "降低思考档位") ||
		failure.GetRetryable() {
		t.Fatalf("输出预算耗尽但没有回答时，未返回可操作的提示：%v", finished)
	}
	if len(stream.events) != 5 || stream.events[2].GetItemCompleted().GetThinking().GetText() != "输出预算用于推理" ||
		stream.events[3].GetUsage().GetThinkingTokens() != 16 {
		t.Fatalf("输出预算耗尽时未保留思考条目或用量：%v", stream.events)
	}
}

func chatResponsesAt(t *testing.T, upstream http.Handler) *testProviderStream {
	t.Helper()
	server := httptest.NewServer(upstream)
	defer server.Close()
	target := &handler{client: server.Client()}
	stream := &testProviderStream{ctx: t.Context()}
	request := &modelsv1.ProviderChatRequest{
		Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{
			BaseUrl: server.URL, Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES,
		}},
		Chat: &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}},
	}
	if err := target.Chat(request, stream); err != nil {
		t.Fatal(err)
	}
	return stream
}
