package fakemodel_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
)

const chatBody = `{"model":"m","messages":[{"role":"user","content":"你好"}],"stream":true}`

func TestChatCompletionsStreamsScriptAndRecordsRequests(t *testing.T) {
	step := make(chan time.Duration)
	advance := make(chan struct{}, 1)
	script := fakemodel.Script{Responses: []fakemodel.Response{
		{
			Chunks: []fakemodel.Chunk{
				{Reasoning: "先想一想", Fields: map[string]json.RawMessage{"reasoning_details": json.RawMessage(`[{"signature":"opaque"}]`)}},
				{Text: "你好，\n"}, {Text: "世界"},
			},
			DelayMS: 250, Usage: &fakemodel.Usage{InputTokens: 7, OutputTokens: 3}, FinishReason: "length",
		},
		{Chunks: []fakemodel.Chunk{{Text: "第二个请求"}}},
	}}
	ctx, server, fake := startFake(t, script, func(ctx context.Context, delay time.Duration) error {
		select {
		case step <- delay:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-advance:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	// 剧本在服务创建后仍由调用方持有。
	script.Responses[0].Chunks[0].Fields["reasoning_details"][0] = '!'
	response := sendChat(t, ctx, server, "?probe=one", chatBody)
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("聊天响应为 HTTP %d，响应头 %v", response.StatusCode, response.Header)
	}
	scanner := bufio.NewScanner(response.Body)
	first := readFrame(t, scanner)
	if first.ID == "" || first.Model != "m" || first.Object != "chat.completion.chunk" {
		t.Fatalf("首块元数据不符：%+v", first)
	}
	assertChoice(t, first, `{"role":"assistant","reasoning_content":"先想一想","reasoning_details":[{"signature":"opaque"}]}`, nil)

	requests := fake.Requests()
	if len(requests) != 1 {
		t.Fatalf("读取到 %d 条请求，期望 1 条", len(requests))
	}
	request := requests[0]
	if request.Method != http.MethodPost || request.Path != "/chat/completions?probe=one" || string(request.Body) != chatBody ||
		request.Header.Get("Content-Type") != "application/json" || request.Header.Get("Authorization") != "Bearer test-key" ||
		request.Header.Get("Host") != strings.TrimPrefix(server.URL, "http://") {
		t.Fatalf("记录的请求不符：%+v", request)
	}
	request.Body[0] = '!'
	request.Header["Authorization"][0] = "changed"
	if recorded := fake.Requests()[0]; recorded.Header.Get("Authorization") != "Bearer test-key" || string(recorded.Body) != chatBody {
		t.Fatalf("改动快照影响了请求记录：%+v", recorded)
	}

	// 第一条流留在分片间等待时，第二条请求仍能完整响应。
	second := sendChat(t, ctx, server, "", chatBody)
	secondScanner := bufio.NewScanner(second.Body)
	secondFrame := readFrame(t, secondScanner)
	assertChoice(t, secondFrame, `{"role":"assistant","content":"第二个请求"}`, nil)
	if secondFrame.ID == first.ID {
		t.Fatalf("不同聊天请求使用了同一个响应 ID %q", first.ID)
	}
	assertDone(t, secondScanner)
	for _, delta := range []string{`{"content":"你好，\n"}`, `{"content":"世界"}`} {
		select {
		case delay := <-step:
			if delay != 250*time.Millisecond {
				t.Fatalf("块间延迟为 %v，期望 250ms", delay)
			}
		case <-ctx.Done():
			t.Fatal("未进入下一块的等待")
		}
		advance <- struct{}{}
		frame := readFrame(t, scanner)
		if frame.ID != first.ID {
			t.Fatalf("同一个聊天响应的 ID 发生变化：%q → %q", first.ID, frame.ID)
		}
		assertChoice(t, frame, delta, nil)
	}
	reason := "length"
	assertChoice(t, readFrame(t, scanner), `{}`, &reason)
	usage := readFrame(t, scanner)
	if usage.Choices == nil || len(usage.Choices) != 0 || !reflect.DeepEqual(usage.Usage, map[string]int{
		"prompt_tokens": 7, "completion_tokens": 3, "total_tokens": 10,
	}) {
		t.Fatalf("用量块不符：%+v", usage)
	}
	assertDone(t, scanner)
	if requests := fake.Requests(); len(requests) != 2 || requests[1].Path != "/chat/completions" {
		t.Fatalf("并行请求记录不符：%+v", requests)
	}
}

func TestChatModelsAndScriptOrder(t *testing.T) {
	ctx, server, fake := startFake(t, fakemodel.Script{
		Models: []string{"m", "思考模型"}, Responses: []fakemodel.Response{{FinishReason: "stop"}},
	}, nil)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var list struct {
		Object string `json:"object"`
		Data   []struct {
			ID     string `json:"id"`
			Object string `json:"object"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&list); err != nil || response.StatusCode != http.StatusOK ||
		list.Object != "list" || len(list.Data) != 2 || list.Data[0].ID != "m" || list.Data[1].ID != "思考模型" || list.Data[0].Object != "model" {
		t.Fatalf("模型列表不符：HTTP %d，%+v，%v", response.StatusCode, list, err)
	}
	if response := sendChat(t, ctx, server, "", `{`); response.StatusCode != http.StatusBadRequest {
		t.Fatalf("无效请求应返回 400，实际为 %d", response.StatusCode)
	}
	response = sendChat(t, ctx, server, "", chatBody)
	scanner := bufio.NewScanner(response.Body)
	stop := "stop"
	assertChoice(t, readFrame(t, scanner), `{"role":"assistant"}`, &stop)
	assertDone(t, scanner)
	response = sendChat(t, ctx, server, "", chatBody)
	if response.StatusCode != http.StatusInternalServerError {
		t.Fatalf("剧本用完应返回 500，实际为 %d", response.StatusCode)
	}
	requests := fake.Requests()
	if len(requests) != 4 || requests[0].Method != http.MethodGet || requests[0].Path != "/models" || len(requests[0].Body) != 0 || string(requests[1].Body) != "{" {
		t.Fatalf("请求记录不符：%+v", requests)
	}
}

func TestChatHTTPFaults(t *testing.T) {
	for _, tc := range []struct {
		name                          string
		fault                         fakemodel.Fault
		status                        int
		kind, code, param, retryAfter string
	}{
		{name: "认证失败", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 401}, status: 401, kind: "invalid_request_error", code: "invalid_api_key"},
		{name: "无权访问", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 403}, status: 403, kind: "invalid_request_error", code: "permission_denied"},
		{name: "模型不存在", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 404}, status: 404, kind: "invalid_request_error", code: "model_not_found"},
		{name: "限流等待秒数", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429, RetryAfter: "7"}, status: 429, kind: "rate_limit_error", code: "rate_limit_exceeded", retryAfter: "7"},
		{name: "限流等待日期", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429, RetryAfter: "Wed, 21 Oct 2037 07:28:00 GMT"}, status: 429, kind: "rate_limit_error", code: "rate_limit_exceeded", retryAfter: "Wed, 21 Oct 2037 07:28:00 GMT"},
		{name: "限流默认等待", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429}, status: 429, kind: "rate_limit_error", code: "rate_limit_exceeded", retryAfter: "1"},
		{name: "模型服务错误", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 500}, status: 500, kind: "server_error"},
		{name: "模型服务不可用", fault: fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 503}, status: 503, kind: "server_error"},
		{name: "上下文超长", fault: fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}, status: 400, kind: "invalid_request_error", code: "context_length_exceeded", param: "messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, server, _ := startFake(t, fakemodel.Script{Responses: []fakemodel.Response{{Fault: &tc.fault}}}, nil)
			response := sendChat(t, ctx, server, "", chatBody)
			var payload struct {
				Error struct {
					Type, Code, Message, Param string
				}
			}
			if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.status || response.Header.Get("Content-Type") != "application/json" ||
				response.Header.Get("Retry-After") != tc.retryAfter || payload.Error.Type != tc.kind ||
				payload.Error.Code != tc.code || payload.Error.Param != tc.param || payload.Error.Message == "" {
				t.Fatalf("错误响应不符：HTTP %d，%v，%+v", response.StatusCode, response.Header, payload)
			}
			if tc.fault.Kind == fakemodel.FaultContextOverflow && !strings.Contains(payload.Error.Message, "maximum context length") {
				t.Fatalf("超长错误缺少上下文上限说明：%s", payload.Error.Message)
			}
		})
	}
}

func TestChatStreamFaults(t *testing.T) {
	for _, fault := range []fakemodel.FaultKind{fakemodel.FaultDisconnect, fakemodel.FaultIdle} {
		t.Run(string(fault), func(t *testing.T) {
			ctx, server, _ := startFake(t, fakemodel.Script{Responses: []fakemodel.Response{{
				Chunks: []fakemodel.Chunk{{Text: "第一块"}, {Text: "第二块"}, {Text: "不会发送"}},
				Fault:  &fakemodel.Fault{Kind: fault, AfterChunks: 2}, FinishReason: "stop",
			}}}, nil)
			requestCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			response := sendChat(t, requestCtx, server, "", chatBody)
			scanner := bufio.NewScanner(response.Body)
			assertChoice(t, readFrame(t, scanner), `{"role":"assistant","content":"第一块"}`, nil)
			assertChoice(t, readFrame(t, scanner), `{"content":"第二块"}`, nil)
			if fault == fakemodel.FaultDisconnect {
				if scanner.Scan() || !errors.Is(scanner.Err(), io.ErrUnexpectedEOF) {
					t.Fatalf("断流应直接断开 HTTP 连接，读到 %q，错误 %v", scanner.Text(), scanner.Err())
				}
				return
			}
			read := make(chan error, 1)
			go func() {
				if scanner.Scan() {
					read <- errors.New("空闲期间收到额外分片")
					return
				}
				read <- scanner.Err()
			}()
			select {
			case err := <-read:
				t.Fatalf("空闲期间应保持连接：%v", err)
			case <-time.After(50 * time.Millisecond):
			}
			cancel()
			select {
			case err := <-read:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("客户端取消后应结束读取：%v", err)
				}
			case <-ctx.Done():
				t.Fatal("客户端取消后读取未结束")
			}
		})
	}
}

func TestRejectInvalidScript(t *testing.T) {
	for _, tc := range []struct {
		response fakemodel.Response
		want     string
	}{
		{response: fakemodel.Response{DelayMS: -1}, want: "delayMs"},
		{response: fakemodel.Response{Usage: &fakemodel.Usage{InputTokens: -1}}, want: "usage"},
		{response: fakemodel.Response{Fault: &fakemodel.Fault{Kind: "unknown"}}, want: "未知故障类型"},
		{response: fakemodel.Response{Fault: &fakemodel.Fault{Kind: fakemodel.FaultIdle, AfterChunks: 1}}, want: "afterChunks"},
		{response: fakemodel.Response{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 200}}, want: "HTTP 状态"},
		{response: fakemodel.Response{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429, RetryAfter: "soon"}}, want: "retryAfter"},
		{response: fakemodel.Response{Chunks: []fakemodel.Chunk{{Fields: map[string]json.RawMessage{"custom": json.RawMessage(`{`)}}}}, want: "fields"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			_, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{tc.response}}, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("应拒绝无效剧本并指出 %s，实际错误为 %v", tc.want, err)
			}
		})
	}
}

func startFake(t *testing.T, script fakemodel.Script, wait func(context.Context, time.Duration) error) (context.Context, *httptest.Server, *fakemodel.Server) {
	t.Helper()
	fake, err := fakemodel.New(script, wait)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx, server, fake
}

func sendChat(t *testing.T, ctx context.Context, server *httptest.Server, query, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/chat/completions"+query, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-key")
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

type streamFrame struct {
	ID, Model, Object string
	Choices           []struct {
		Index        int
		Delta        map[string]any
		FinishReason *string `json:"finish_reason"`
	}
	Usage map[string]int
}

func readFrame(t *testing.T, scanner *bufio.Scanner) streamFrame {
	t.Helper()
	var frame streamFrame
	if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "data: ") {
		t.Fatalf("未收到 SSE 数据：%q，%v", scanner.Text(), scanner.Err())
	}
	if err := json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), &frame); err != nil {
		t.Fatal(err)
	}
	if !scanner.Scan() || scanner.Text() != "" {
		t.Fatalf("SSE 事件缺少空行：%q，%v", scanner.Text(), scanner.Err())
	}
	return frame
}

func assertChoice(t *testing.T, frame streamFrame, delta string, reason *string) {
	t.Helper()
	var want map[string]any
	if err := json.Unmarshal([]byte(delta), &want); err != nil {
		t.Fatal(err)
	}
	if len(frame.Choices) != 1 || frame.Choices[0].Index != 0 ||
		!reflect.DeepEqual(frame.Choices[0].Delta, want) || !reflect.DeepEqual(frame.Choices[0].FinishReason, reason) {
		t.Fatalf("SSE 分片不符：%+v，期望 %s，结束原因为 %v", frame, delta, reason)
	}
}

func assertDone(t *testing.T, scanner *bufio.Scanner) {
	t.Helper()
	if !scanner.Scan() || scanner.Text() != "data: [DONE]" || !scanner.Scan() || scanner.Text() != "" || scanner.Scan() || scanner.Err() != nil {
		t.Fatalf("SSE 未正常结束：%q，%v", scanner.Text(), scanner.Err())
	}
}
