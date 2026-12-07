package llmapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/grpc"
)

type testTransport func(*http.Request) (*http.Response, error)

func (transport testTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}

type testProviderStream struct {
	grpc.ServerStream
	ctx      context.Context
	finished *commonv1.RunFinished
	events   []*commonv1.RunEvent
}

func (s *testProviderStream) Context() context.Context { return s.ctx }

func (s *testProviderStream) Send(response *modelsv1.ProviderChatResponse) error {
	s.events = append(s.events, response.GetEvent())
	if finished := response.GetEvent().GetRunFinished(); finished != nil {
		s.finished = finished
	}
	return nil
}

func TestChatIdleDeadlineUsesDataEvents(t *testing.T) {
	for _, example := range []struct {
		name        string
		protocol    modelsv1.ModelProtocol
		firstFrame  string
		wantTimeout time.Duration
	}{
		{"Chat Completions 只有注释心跳", modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, ": heartbeat\n\n", 300 * time.Second},
		{"Chat Completions 数据事件延长时限", modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, "data: {\"choices\":[]}\n\n", 480 * time.Second},
		{"Responses 只有注释心跳", modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES, ": heartbeat\n\n", 300 * time.Second},
		{"Responses 数据事件延长时限", modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES, "data: {\"type\":\"response.in_progress\"}\n\n", 480 * time.Second},
		{"Gemini 只有注释心跳", modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI, ": heartbeat\n\n", 300 * time.Second},
		{"Gemini 数据事件延长时限", modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI, "data: {\"candidates\":[]}\n\n", 480 * time.Second},
	} {
		t.Run(example.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				client := &http.Client{Transport: testTransport(func(request *http.Request) (*http.Response, error) {
					reader, writer := io.Pipe()
					go func() {
						<-request.Context().Done()
						_ = reader.CloseWithError(request.Context().Err())
					}()
					go func() {
						defer func() { _ = writer.Close() }()
						for _, frame := range []string{example.firstFrame, ": heartbeat\n\n"} {
							select {
							case <-time.After(180 * time.Second):
							case <-request.Context().Done():
								return
							}
							if _, err := io.WriteString(writer, frame); err != nil {
								return
							}
						}
						<-request.Context().Done()
					}()
					return &http.Response{
						StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader,
					}, nil
				})}
				target := &handler{client: client}
				stream := &testProviderStream{ctx: t.Context()}
				request := &modelsv1.ProviderChatRequest{
					Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{
						BaseUrl: "http://model.test", Protocol: example.protocol,
					}},
					Chat: &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}},
				}
				if err := target.Chat(request, stream); err != nil {
					t.Fatal(err)
				}
				if elapsed := time.Since(start); elapsed != example.wantTimeout ||
					stream.finished.GetError().GetCode() != "MODEL_TIMEOUT" || !stream.finished.GetError().GetRetryable() {
					t.Fatalf("等待时长为 %v，期望 %v，终态 %v", elapsed, example.wantTimeout, stream.finished)
				}
			})
		})
	}
}

func TestChatClassifiesRetryAfterAndQuota(t *testing.T) {
	const status429 = http.StatusTooManyRequests
	upstream, err := fakemodel.New(fakemodel.Script{Models: []string{"demo"}, Responses: []fakemodel.Response{
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: status429, RetryAfter: "3"}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultQuotaExceeded}},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	target := &handler{client: &http.Client{Transport: testTransport(func(request *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		upstream.ServeHTTP(recorder, request)
		return recorder.Result(), nil
	})}}
	request := &modelsv1.ProviderChatRequest{
		Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{
			BaseUrl: "http://model.test", Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS,
		}},
		Chat: &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}},
	}
	for _, example := range []struct {
		code      string
		retryable bool
		delayMS   int64
	}{
		{"MODEL_RATE_LIMITED", true, 3000},
		{"MODEL_QUOTA_EXCEEDED", false, 0},
	} {
		stream := &testProviderStream{ctx: t.Context()}
		if err := target.Chat(request, stream); err != nil {
			t.Fatal(err)
		}
		failure := stream.finished.GetError()
		if failure.GetCode() != example.code || failure.GetRetryable() != example.retryable || failure.GetRetryAfterMs() != example.delayMS {
			t.Fatalf("收到 %v，期望 %+v", failure, example)
		}
	}
}
