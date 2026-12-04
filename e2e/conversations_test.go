//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	systemv1 "github.com/Mr-zj388/qisheng/gen/go/system/v1"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	conversationsAPI  = "/api/conversations"
	modelProvidersAPI = "/api/models/providers"
	conversationKey   = "fake-conversation-key-61db"
	jsonlTimePattern  = "2006-01-02T15:04:05.000Z"
)

func TestConsoleConversationTracer(t *testing.T) {
	script := filepath.Join(t.TempDir(), "tracer.json")
	if err := os.WriteFile(script, []byte(`{
		"models": ["e2e-model"],
		"responses": [
			{"chunks":[{"text":"先到"},{"text":"后到"}],"delayMs":800,"finishReason":"stop","usage":{"inputTokens":17,"outputTokens":2}},
			{"chunks":[{"text":"仍在"},{"text":"生成"}],"delayMs":800,"finishReason":"stop"},
			{"fault":{"kind":"http","status":401}}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := startFakeModel(t, script)
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var conversationPath string
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusMethodNotAllowed)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()

		for _, body := range []string{
			`{"name":"不支持的协议","modelId":"e2e-model","protocol":"MODEL_PROTOCOL_GEMINI","baseUrl":"https://example.test"}`,
			`{"name":"地址含口令","modelId":"e2e-model","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":"https://user:password@example.test"}`,
		} {
			api.json(http.MethodPost, modelProvidersAPI, body, http.StatusUnprocessableEntity, nil)
		}
		var registered modelsv1.CreateProviderResponse
		payload := fmt.Sprintf(`{"name":"假模型","modelId":"e2e-model","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q,"apiKey":%q}`, upstream, conversationKey)
		api.json(http.MethodPost, modelProvidersAPI, payload, http.StatusCreated, &registered)
		if !registered.GetHasApiKey() || registered.GetModel().GetCapabilities().GetContextWindowTokens() != 32768 {
			t.Fatalf("登记结果缺少密钥状态或默认模型能力：%v", &registered)
		}

		var created conversationsv1.CreateConversationResponse
		api.json(http.MethodPost, conversationsAPI, "", http.StatusCreated, &created)
		id := created.GetConversation().GetMetadata().GetId()
		conversationPath = conversationsAPI + "/" + id
		api.json(http.MethodPost, conversationPath+"/ask", `{"text":"  "}`, http.StatusUnprocessableEntity, nil)

		stream := api.subscribe(conversationPath)
		defer stream.close()
		first := api.ask(conversationPath, "第一问")
		stream.until("run_started")
		stream.until("item_started")
		firstDelta := stream.until("item_delta")
		at := time.Now()
		if firstDelta.GetRunId() != first || firstDelta.GetRun().GetItemDelta().GetText() != "先到" {
			t.Fatalf("首个增量不符：%v", firstDelta)
		}
		secondDelta := stream.until("item_delta")
		if secondDelta.GetRun().GetItemDelta().GetText() != "后到" || time.Since(at) < 200*time.Millisecond {
			t.Fatalf("流式数据没有分块到达：%v，间隔 %v", secondDelta, time.Since(at))
		}
		stream.until("item_completed")
		finished := stream.until("run_finished").GetRun().GetRunFinished()
		if finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED || finished.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
			t.Fatalf("运行未正常结束：%v", finished)
		}
		checkConversationJournal(t, dataDir, id)

		second := api.ask(conversationPath, "第二问")
		if delta := stream.until("item_delta"); delta.GetRunId() != second || delta.GetRun().GetItemDelta().GetText() != "仍在" {
			t.Fatalf("第二次运行未开始输出：%v", delta)
		}
		api.json(http.MethodPost, conversationPath+"/ask", `{"text":"并发提问"}`, http.StatusConflict, nil)
		stream.close()
		api.waitForAnswer(conversationPath, "仍在生成")

		authStream := api.subscribe(conversationPath)
		defer authStream.close()
		runID := api.ask(conversationPath, "检查密钥")
		failure := authStream.until("run_finished")
		modelError := failure.GetRun().GetRunFinished().GetError()
		if failure.GetRunId() != runID || modelError.GetCode() != "MODEL_AUTH_FAILED" || !strings.Contains(modelError.GetMessage(), "API Key") {
			t.Fatalf("401 未得到明确的模型密钥错误：%v", failure)
		}
	})

	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		var list conversationsv1.ListConversationsResponse
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &list)
		if len(list.GetItems()) != 1 || conversationsAPI+"/"+list.GetItems()[0].GetMetadata().GetId() != conversationPath {
			t.Fatalf("重启后会话列表不符：%v", &list)
		}
		var detail conversationsv1.GetConversationResponse
		api.json(http.MethodGet, conversationPath, "", http.StatusOK, &detail)
		want := []string{"第一问", "先到后到", "第二问", "仍在生成", "检查密钥"}
		if len(detail.GetItems()) != len(want) {
			t.Fatalf("重启后条目数量不符：%v", &detail)
		}
		for i, item := range detail.GetItems() {
			if got := item.GetMessage().GetContent()[0].GetText().GetText(); got != want[i] {
				t.Errorf("重启后的第 %d 条内容为 %q，期望 %q", i+1, got, want[i])
			}
		}
		if detail.GetLastRun().GetError().GetCode() != "MODEL_AUTH_FAILED" {
			t.Errorf("重启后没有保留运行失败原因：%v", detail.GetLastRun())
		}
	})
}

type conversationRequests struct {
	t      *testing.T
	ctx    context.Context
	client *http.Client
	origin string
}

func (a conversationRequests) send(method, path, body string) (int, []byte) {
	a.t.Helper()
	req, err := http.NewRequestWithContext(a.ctx, method, a.origin+path, strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := a.client.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		a.t.Fatal(err)
	}
	return response.StatusCode, data
}

func (a conversationRequests) json(method, path, body string, want int, message proto.Message) {
	a.t.Helper()
	status, raw := a.send(method, path, body)
	var envelope struct {
		Code int
		Data json.RawMessage
	}
	if status != want || bytes.Contains(raw, []byte(conversationKey)) || json.Unmarshal(raw, &envelope) != nil || envelope.Code != status {
		a.t.Fatalf("%s %s 返回 HTTP %d，期望 %d，响应 %s", method, path, status, want, raw)
	}
	if message != nil {
		if err := protojson.Unmarshal(envelope.Data, message); err != nil {
			a.t.Fatalf("读取 %s 的契约响应：%v", path, err)
		}
	}
}

func (a conversationRequests) waitReady(path string, want int) {
	a.t.Helper()
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		status, body := a.send(http.MethodGet, path, "")
		if status == want {
			return
		}
		if status != http.StatusServiceUnavailable {
			a.t.Fatalf("等待 %s 时返回 HTTP %d，响应 %s", path, status, body)
		}
		select {
		case <-tick.C:
		case <-a.ctx.Done():
			a.t.Fatalf("等待 %s 就绪超时", path)
		}
	}
}

func (a conversationRequests) waitForAdapter() {
	a.t.Helper()
	const path = "/api/system/plugins"
	a.waitReady(path, http.StatusOK)
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		var list systemv1.ListPluginsResponse
		a.json(http.MethodGet, path, "", http.StatusOK, &list)
		for _, plugin := range list.GetPlugins() {
			if plugin.GetId() == "llmapi" && plugin.GetState() == kernelv1.PluginState_PLUGIN_STATE_RUNNING {
				return
			}
		}
		select {
		case <-tick.C:
		case <-a.ctx.Done():
			a.t.Fatal("等待 llmapi 就绪超时")
		}
	}
}

func (a conversationRequests) ask(path, text string) string {
	a.t.Helper()
	var result conversationsv1.AskResponse
	start := time.Now()
	a.json(http.MethodPost, path+"/ask", fmt.Sprintf(`{"text":%q}`, text), http.StatusAccepted, &result)
	elapsed := time.Since(start)
	if id, err := uuid.Parse(result.GetRunId()); err != nil || id.Version() != 7 ||
		result.GetEventsUrl() != path+"/events" || elapsed >= 100*time.Millisecond {
		a.t.Fatalf("提问必须在 100 毫秒内返回有效运行 ID，耗时 %v，结果 %v", elapsed, &result)
	}
	return result.GetRunId()
}

func (a conversationRequests) waitForAnswer(path, answer string) {
	a.t.Helper()
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		var result conversationsv1.GetConversationResponse
		a.json(http.MethodGet, path, "", http.StatusOK, &result)
		items := result.GetItems()
		if result.GetLastRun().GetStatus() == commonv1.RunStatus_RUN_STATUS_COMPLETED &&
			items[len(items)-1].GetMessage().GetContent()[0].GetText().GetText() == answer {
			return
		}
		select {
		case <-tick.C:
		case <-a.ctx.Done():
			a.t.Fatalf("断开 SSE 后未获得完整回答：%v", &result)
		}
	}
}

type conversationStream struct {
	t           *testing.T
	reader      *bufio.Reader
	body        io.ReadCloser
	closeClient func()
	sequence    int64
}

func (a conversationRequests) subscribe(path string) *conversationStream {
	a.t.Helper()
	client := *a.client
	client.Timeout = 0
	req, err := http.NewRequestWithContext(a.ctx, http.MethodGet, a.origin+path+"/events", nil)
	if err != nil {
		a.t.Fatal(err)
	}
	response, err := client.Do(req)
	if err != nil {
		a.t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" ||
		response.Header.Get("Cache-Control") != "no-store" {
		_ = response.Body.Close()
		a.t.Fatalf("SSE 响应不符：%d %v", response.StatusCode, response.Header)
	}
	return &conversationStream{t: a.t, reader: bufio.NewReader(response.Body), body: response.Body, closeClient: client.CloseIdleConnections}
}

func (s *conversationStream) close() {
	_ = s.body.Close()
	s.closeClient()
}

func (s *conversationStream) until(eventType string) *conversationsv1.ConversationEvent {
	s.t.Helper()
	var id, event string
	for {
		raw, err := s.reader.ReadString('\n')
		if err != nil {
			s.t.Fatalf("等待 SSE %s：%v", eventType, err)
		}
		line := strings.TrimRight(raw, "\r\n")
		field, value, _ := strings.Cut(line, ": ")
		switch field {
		case "id":
			id = value
		case "event":
			event = value
		case "data":
			var record conversationsv1.ConversationEvent
			if err := protojson.Unmarshal([]byte(value), &record); err != nil {
				s.t.Fatal(err)
			}
			persistent := event != "item_delta" && event != "item_started"
			baseID := fmt.Sprint(record.GetSequence())
			if record.GetType() != event || (persistent && (id != baseID || record.GetSequence() <= s.sequence)) ||
				(!persistent && !strings.HasPrefix(id, baseID+".")) {
				s.t.Fatalf("SSE ID 或类型不符：%s %s %v", id, event, &record)
			}
			if persistent {
				s.sequence = record.GetSequence()
			}
			if event == eventType {
				return &record
			}
		}
	}
}

func checkConversationJournal(t *testing.T, dataDir, id string) {
	t.Helper()
	root := filepath.Join(dataDir, "plugins", "conversations", "files", "sessions")
	paths, err := filepath.Glob(filepath.Join(root, "*", "*", "*", id+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("会话日志路径不符：%v %v", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	const records = 6
	lines := bytes.Split(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), []byte("\n"))
	if len(lines) != records+1 || len(lines[records]) != 0 {
		t.Fatalf("会话日志应包含六个完整记录：%s", data)
	}
	for i, line := range lines[:records] {
		var event conversationsv1.ConversationEvent
		if err := protojson.Unmarshal(line, &event); err != nil || event.GetSequence() != int64(i+1) {
			t.Fatalf("会话日志第 %d 行不符合契约：%s，%v", i+1, line, err)
		}
		if _, err := time.Parse(jsonlTimePattern, event.GetAt()); err != nil {
			t.Fatalf("会话日志时间格式不符：%v", err)
		}
	}
	wanted, err := os.ReadFile(filepath.Join("testdata", "conversation.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	idPattern := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`)
	aliases := map[string]string{}
	normalized := idPattern.ReplaceAllStringFunc(string(data), func(id string) string {
		if aliases[id] == "" {
			aliases[id] = fmt.Sprintf("uuid-%d", len(aliases)+1)
		}
		return aliases[id]
	})
	atPattern := regexp.MustCompile(`\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z`)
	normalized = atPattern.ReplaceAllString(normalized, "2026-12-04T00:00:00.000Z")
	if strings.TrimSpace(normalized) != strings.TrimSpace(strings.ReplaceAll(string(wanted), "\r\n", "\n")) {
		t.Fatalf("JSONL 格式与样例不符：\n%s", normalized)
	}
}
