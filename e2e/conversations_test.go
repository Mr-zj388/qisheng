//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	systemv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/system/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	_ "modernc.org/sqlite"
)

const (
	conversationsAPI  = "/api/conversations"
	modelProvidersAPI = "/api/models/providers"
	conversationKey   = "fake-conversation-key-61db"
	jsonlTimePattern  = "2006-01-02T15:04:05.000Z"
)

func TestConsoleConversationTracer(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var conversationPath string
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()

		var created conversationsv1.CreateConversationResponse
		api.json(http.MethodPost, conversationsAPI, "", http.StatusCreated, &created)
		id := created.GetConversation().GetMetadata().GetId()
		conversationPath = conversationsAPI + "/" + id
		upstream := startFakeModelWithScript(t, fakemodel.Script{
			Models:       []string{"e2e-model"},
			SnapshotFile: conversationLogPath(t, dataDir, id),
			Responses: []fakemodel.Response{
				{
					Chunks:       []fakemodel.Chunk{{Text: "先到", BeforeGate: "first-request"}, {Text: "后到", BeforeGate: "first-tail"}},
					FinishReason: "stop", Usage: &fakemodel.Usage{InputTokens: 17, OutputTokens: 2},
				},
				{
					Chunks:       []fakemodel.Chunk{{Text: "仍在", BeforeGate: "second-request"}, {Text: "生成", BeforeGate: "second-tail"}},
					FinishReason: "stop",
				},
				{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusUnauthorized}},
			},
			TitleResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "首轮标题", BeforeGate: "title-request"}}}},
		})
		for _, body := range []string{
			`{"name":"不支持的协议","modelId":"e2e-model","protocol":"MODEL_PROTOCOL_UNSPECIFIED","baseUrl":"https://example.test"}`,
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

		api.json(http.MethodPost, conversationPath+"/ask", `{"text":"  "}`, http.StatusUnprocessableEntity, nil)

		stream := api.subscribe(conversationPath)
		defer stream.close()
		first := api.ask(conversationPath, "第一问")
		api.assertUpstreamContext(upstream, conversationPath, first, 1, "user:第一问")
		api.releaseGate(upstream, "first-request")
		stream.until("run_started")
		stream.until("item_started")
		firstDelta := stream.until("item_delta")
		if firstDelta.GetRunId() != first || firstDelta.GetRun().GetItemDelta().GetText() != "先到" {
			t.Fatalf("首个增量不符：%v", firstDelta)
		}
		api.releaseGate(upstream, "first-tail")
		secondDelta := stream.until("item_delta")
		if secondDelta.GetRun().GetItemDelta().GetText() != "后到" {
			t.Fatalf("第二个增量不符：%v", secondDelta)
		}
		stream.until("item_completed")
		finished := stream.until("run_finished").GetRun().GetRunFinished()
		if finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED || finished.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
			t.Fatalf("运行未正常结束：%v", finished)
		}
		sent, logged := api.waitForModelRequestSnapshot(upstream, "?snapshot=1&purpose=title", 1)
		audit := logged[len(logged)-1].GetTitleRequested()
		if len(sent) != 2 || sent[1] != "user:第一问" ||
			logged[len(logged)-2].GetRun().GetRunFinished().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED ||
			audit.GetQuestionEventId() != logged[1].GetId() || audit.GetPurpose() != "title" ||
			audit.GetModel().GetModelId() != "e2e-model" || sent[0] != "system:"+audit.GetSystemPrompt() ||
			audit.GetMaxOutputTokens() != 256 {
			t.Fatalf("模型收到标题请求前应已看到首轮终态和完整的标题请求日志：%v，%v", sent, audit)
		}
		api.releaseGate(upstream, "title-request")
		stream.until("title_set")
		checkConversationJournal(t, dataDir, id)

		second := api.ask(conversationPath, "第二问")
		api.assertUpstreamContext(upstream, conversationPath, second, 2, "user:第一问", "assistant:先到后到", "user:第二问")
		api.releaseGate(upstream, "second-request")
		if delta := stream.until("item_delta"); delta.GetRunId() != second || delta.GetRun().GetItemDelta().GetText() != "仍在" {
			t.Fatalf("第二次运行未开始输出：%v", delta)
		}
		api.json(http.MethodPost, conversationPath+"/ask", `{"text":"并发提问"}`, http.StatusConflict, nil)
		stream.close()
		api.releaseGate(upstream, "second-tail")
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

func TestConversationAskLatencyWithBusyIndex(t *testing.T) {
	const samples = 5
	script := filepath.Join(t.TempDir(), "latency.json")
	responses := append([]fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "预热"}}, FinishReason: "stop"}},
		slices.Repeat([]fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "完成", BeforeGate: "measured"}}, FinishReason: "stop"}}, samples)...)
	data, err := json.Marshal(fakemodel.Script{Models: []string{"e2e-model"}, Responses: responses})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, data, 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := startFakeModel(t, script)
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.registerModel(upstream)
		warm := api.create()
		api.ask(warm, "预热")
		api.waitForAnswer(warm, "预热")

		paths := make([]string, samples)
		for i := range paths {
			paths[i] = api.create()
		}
		// 只用数据库锁注入写入竞争。耗时和结果都从公开 HTTP 接口观察。
		db, err := sql.Open("sqlite", filepath.Join(dataDir, "plugins", "conversations", "conversations.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout = 5000"); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		durations := make([]time.Duration, 0, samples)
		for _, path := range paths {
			start := time.Now()
			api.ask(path, "索引写锁期间提问")
			durations = append(durations, time.Since(start))
		}
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Fatal(err)
		}
		slices.Sort(durations)
		median := durations[len(durations)/2]
		t.Logf("索引锁竞争下预热后的提问耗时：%v，中位数 %v", durations, median)
		if median >= 100*time.Millisecond {
			t.Fatalf("提问耗时中位数为 %v，要求低于 100 毫秒", median)
		}
		api.releaseGate(upstream, "measured")
		for _, path := range paths {
			api.waitForAnswer(path, "完成")
		}
	})
}

func TestConversationRunDeadline(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{
		Models:    []string{"e2e-model"},
		Responses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "不能到达", BeforeGate: "held"}}}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstreamCanceled := make(chan error, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { upstreamCanceled <- r.Context().Err() }()
		fake.ServeHTTP(w, r)
	}))
	defer upstream.Close()
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte("plugins:\n  conversations:\n    runTimeoutMs: 2000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.registerModel(upstream.URL)
		path := api.create()
		stream := api.subscribe(path)
		defer stream.close()
		runID := api.ask(path, "等待超过运行期限")
		event := stream.until("run_finished")
		finish := event.GetRun().GetRunFinished()
		if event.GetRunId() != runID || finish.GetStatus() != commonv1.RunStatus_RUN_STATUS_FAILED ||
			finish.GetError().GetCode() != "CONVERSATION_RUN_TIMEOUT" {
			t.Fatalf("没有收到运行超时终态：%v", event)
		}
		select {
		case err := <-upstreamCanceled:
			if err != context.Canceled {
				t.Fatalf("上游请求没有被取消：%v", err)
			}
		case <-ctx.Done():
			t.Fatal("没有观察到上游请求被取消")
		}
		var detail conversationsv1.GetConversationResponse
		api.json(http.MethodGet, path, "", http.StatusOK, &detail)
		if detail.GetActiveRunId() != "" || !proto.Equal(detail.GetLastRun(), finish) {
			t.Fatalf("超时终态没有写入日志：%v", &detail)
		}
	})
}

func (a conversationRequests) registerModel(upstream string) {
	a.t.Helper()
	a.waitReady(modelProvidersAPI, http.StatusOK)
	a.waitReady(conversationsAPI, http.StatusOK)
	a.waitForAdapter()
	payload := fmt.Sprintf(`{"name":"假模型","modelId":"e2e-model","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q,"apiKey":%q}`, upstream, conversationKey)
	a.json(http.MethodPost, modelProvidersAPI, payload, http.StatusCreated, nil)
}

func (a conversationRequests) create() string {
	a.t.Helper()
	var created conversationsv1.CreateConversationResponse
	a.json(http.MethodPost, conversationsAPI, "", http.StatusCreated, &created)
	return conversationsAPI + "/" + created.GetConversation().GetMetadata().GetId()
}

func (a conversationRequests) releaseGate(upstream, gate string) {
	a.t.Helper()
	status, body, err := request(a.ctx, a.client, http.MethodPost, upstream+"/__fakemodel/gates/"+gate+"/release")
	if err != nil || status != http.StatusNoContent {
		a.t.Fatalf("放行闸门 %q：HTTP %d %s，%v", gate, status, body, err)
	}
}

func (a conversationRequests) waitForModelRequest(upstream string, count int) ([]string, []*conversationsv1.ConversationEvent) {
	sent, records := a.waitForModelRequestSnapshot(upstream, "?snapshot=1", count)
	return conversationHistory(a.t, sent), records
}

// 单独校验这次运行的日期消息，其余消息仍须与日志逐项一致。
func conversationHistory(t *testing.T, sent []string) []string {
	t.Helper()
	pos := 0
	if len(sent) > 0 && strings.HasPrefix(sent[0], "system:") {
		pos++
	}
	if pos >= len(sent) || !strings.HasPrefix(sent[pos], "user:当前本地日期与时区：") || !strings.Contains(sent[pos], "UTC") {
		t.Fatalf("缺少独立日期上下文 %v", sent)
	}
	return slices.Delete(sent, pos, pos+1)
}

func (a conversationRequests) waitForModelRequestSnapshot(upstream, query string, count int) ([]string, []*conversationsv1.ConversationEvent) {
	a.t.Helper()
	var requests []struct {
		Body struct {
			Messages []struct{ Role, Content string }
		}
		Snapshot *fakemodel.FileSnapshot
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		status, body, err := request(a.ctx, a.client, http.MethodGet, upstream+"/__fakemodel/requests"+query)
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &requests) != nil {
			a.t.Fatalf("读取假模型请求快照：HTTP %d，%v", status, err)
		}
		if len(requests) > count {
			a.t.Fatalf("假模型已收到 %d 次请求，期望 %d 次", len(requests), count)
		}
		if len(requests) == count {
			record := requests[count-1]
			if record.Snapshot == nil {
				a.t.Fatal("假模型请求记录缺少入口日志快照")
			}
			if record.Snapshot.Error != "" {
				a.t.Fatalf("假模型在请求入口读取日志失败：%s", record.Snapshot.Error)
			}
			var sent []string
			for _, message := range record.Body.Messages {
				sent = append(sent, message.Role+":"+message.Content)
			}
			var records []*conversationsv1.ConversationEvent
			for line := range strings.SplitSeq(strings.TrimSpace(record.Snapshot.Content), "\n") {
				event := &conversationsv1.ConversationEvent{}
				if err := protojson.Unmarshal([]byte(line), event); err != nil {
					a.t.Fatalf("请求进入假模型时捕获的日志无法解析：%v", err)
				}
				records = append(records, event)
			}
			return sent, records
		}
		select {
		case <-tick.C:
		case <-a.ctx.Done():
			a.t.Fatal("假模型尚未收到请求")
		}
	}
}

func (a conversationRequests) assertUpstreamContext(upstream, path, runID string, count int, want ...string) []*conversationsv1.ConversationEvent {
	a.t.Helper()
	sent, records := a.waitForModelRequest(upstream, count)
	var logged []string
	var prompt string
	for _, event := range records {
		switch {
		case event.GetRunId() == runID && event.GetRun().GetRunStarted() != nil:
			prompt = event.GetRun().GetRunStarted().GetSystemPrompt()
		case event.GetQuestion() != nil:
			logged = append(logged, "user:"+event.GetQuestion().GetItem().GetMessage().GetContent()[0].GetText().GetText())
		case event.GetRun().GetItemCompleted() != nil:
			logged = append(logged, "assistant:"+event.GetRun().GetItemCompleted().GetMessage().GetContent()[0].GetText().GetText())
		case event.GetRun().GetRunFinished().GetStatus() == commonv1.RunStatus_RUN_STATUS_INTERRUPTED:
			logged = append(logged, interruptedContext)
		}
	}
	if prompt == "" || !slices.Equal(logged, want) || !slices.Equal(sent, append([]string{"system:" + prompt}, logged...)) {
		a.t.Fatalf("发给模型的上下文与当时的会话日志不一致：发送 %v，已落盘 %v，系统提示 %q", sent, logged, prompt)
	}
	var detail conversationsv1.GetConversationResponse
	a.json(http.MethodGet, path, "", http.StatusOK, &detail)
	if detail.GetActiveRunId() != runID || detail.GetLastRun() != nil {
		a.t.Fatalf("上游仍在首块闸门等待时应已返回运行 ID：%v", &detail)
	}
	return records
}

type conversationRequests struct {
	t      *testing.T
	ctx    context.Context
	client *http.Client
	origin string
}

func TestWaitReadyRetriesTransportErrors(t *testing.T) {
	const body = `{"code":200,"message":"OK","data":null}`
	var attempts atomic.Int32
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch attempts.Add(1) {
		case 1:
			<-r.Context().Done()
		case 2:
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		case 3:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			_, _ = io.WriteString(w, body)
		}
	}))
	defer probe.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := probe.Client()
	client.Timeout = 200 * time.Millisecond
	api := conversationRequests{t: t, ctx: ctx, client: client, origin: probe.URL}
	if got := string(api.waitReady("/", http.StatusOK)); got != body {
		t.Fatalf("就绪探测收到的最终响应为 %q，期望 %q", got, body)
	}
	if got := attempts.Load(); got < 4 {
		t.Fatalf("就绪探测未走完超时、断开、503 后恢复的路径，请求次数 %d", got)
	}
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
	if status != want {
		a.t.Fatalf("%s %s 返回 HTTP %d，期望 %d，响应 %s", method, path, status, want, raw)
	}
	a.decodeJSON(path, status, raw, message)
}

func (a conversationRequests) decodeJSON(path string, status int, raw []byte, message proto.Message) {
	a.t.Helper()
	var envelope struct {
		Code int
		Data json.RawMessage
	}
	if bytes.Contains(raw, []byte(conversationKey)) || json.Unmarshal(raw, &envelope) != nil || envelope.Code != status {
		a.t.Fatalf("%s 的 HTTP %d 响应格式不符或含有密钥", path, status)
	}
	if message != nil {
		if err := protojson.Unmarshal(envelope.Data, message); err != nil {
			a.t.Fatalf("读取 %s 的契约响应：%v", path, err)
		}
	}
}

func (a conversationRequests) waitReady(path string, want int) []byte {
	a.t.Helper()
	body, err := waitForHTTPReady(a.ctx, a.client, a.origin+path, want, nil)
	if err != nil {
		a.t.Fatal(err)
	}
	return body
}

func waitForHTTPReady(ctx context.Context, client *http.Client, url string, want int, checkBody func([]byte) error) ([]byte, error) {
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for ctx.Err() == nil {
		status, body, err := request(ctx, client, http.MethodGet, url)
		if checkBody != nil {
			if err := checkBody(body); err != nil {
				return nil, err
			}
		}
		if err == nil && status == want {
			return body, nil
		}
		if status != 0 && status != want && status != http.StatusServiceUnavailable {
			return nil, fmt.Errorf("等待 %s 时返回 HTTP %d，响应 %s", url, status, body)
		}
		lastErr = err
		if lastErr == nil {
			lastErr = fmt.Errorf("HTTP %d", status)
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
		}
	}
	return nil, fmt.Errorf("等待 %s 就绪结束：%w，最近一次探测：%v", url, ctx.Err(), lastErr)
}

func (a conversationRequests) waitForAdapter() {
	a.t.Helper()
	const path = "/api/system/plugins"
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		var list systemv1.ListPluginsResponse
		a.decodeJSON(path, http.StatusOK, a.waitReady(path, http.StatusOK), &list)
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
	a.json(http.MethodPost, path+"/ask", fmt.Sprintf(`{"text":%q}`, text), http.StatusAccepted, &result)
	if id, err := uuid.Parse(result.GetRunId()); err != nil || id.Version() != 7 || result.GetEventsUrl() != path+"/events" {
		a.t.Fatalf("提问未返回有效运行 ID 和事件地址：%v", &result)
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
	id          string
}

func (a conversationRequests) subscribe(path string) *conversationStream {
	a.t.Helper()
	return a.openEvents(path+"/events", "")
}

func (a conversationRequests) openEvents(path, lastID string) *conversationStream {
	a.t.Helper()
	stream, err := a.tryOpenEvents(path, lastID)
	if err != nil {
		a.t.Fatal(err)
	}
	return stream
}

func (a conversationRequests) tryOpenEvents(path, lastID string) (*conversationStream, error) {
	client := *a.client
	client.Timeout = 0
	req, err := http.NewRequestWithContext(a.ctx, http.MethodGet, a.origin+path, nil)
	if err != nil {
		return nil, err
	}
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" ||
		response.Header.Get("Cache-Control") != "no-store" {
		_ = response.Body.Close()
		return nil, fmt.Errorf("SSE 响应不符：%d %v", response.StatusCode, response.Header)
	}
	return &conversationStream{t: a.t, reader: bufio.NewReader(response.Body), body: response.Body, closeClient: client.CloseIdleConnections}, nil
}

func (s *conversationStream) close() {
	_ = s.body.Close()
	s.closeClient()
}

func (s *conversationStream) until(eventType string) *conversationsv1.ConversationEvent {
	s.t.Helper()
	for {
		if record := s.next(); record.GetType() == eventType {
			return record
		}
	}
}

func (s *conversationStream) next() *conversationsv1.ConversationEvent {
	s.t.Helper()
	id, event, data := s.frame()
	for event == "conversation_list_changed" {
		id, event, data = s.frame()
	}
	var record conversationsv1.ConversationEvent
	if err := protojson.Unmarshal([]byte(data), &record); err != nil {
		s.t.Fatal(err)
	}
	baseID := fmt.Sprint(record.GetSequence())
	switch event {
	case "item_started", "item_delta":
		if !strings.HasPrefix(id, baseID+".") {
			s.t.Fatalf("SSE 增量 ID 不符：%s %s %v", id, event, &record)
		}
	case "items_snapshot":
		if id != baseID && !strings.HasPrefix(id, baseID+".") {
			s.t.Fatalf("SSE 快照 ID 不符：%s %s %v", id, event, &record)
		}
	default:
		if id != baseID || record.GetSequence() <= s.sequence {
			s.t.Fatalf("SSE 持久事件 ID 不符：%s %s %v", id, event, &record)
		}
		s.sequence = record.GetSequence()
	}
	if record.GetType() != event {
		s.t.Fatalf("SSE 类型不符：%s %v", event, &record)
	}
	s.id = id
	return &record
}

func (s *conversationStream) frame() (id, event, data string) {
	s.t.Helper()
	id, event, data, err := s.readFrame()
	if err != nil {
		s.t.Fatalf("等待 SSE 数据：%v", err)
	}
	return id, event, data
}

func (s *conversationStream) readFrame() (id, event, data string, err error) {
	for {
		raw, err := s.reader.ReadString('\n')
		if err != nil {
			return id, event, "", err
		}
		line := strings.TrimRight(raw, "\r\n")
		field, value, _ := strings.Cut(line, ": ")
		switch field {
		case "id":
			id = value
		case "event":
			event = value
		case "data":
			return id, event, value, nil
		}
	}
}

func conversationLogPath(t *testing.T, dataDir, id string) string {
	t.Helper()
	root := filepath.Join(dataDir, "plugins", "conversations", "files", "sessions")
	paths, err := filepath.Glob(filepath.Join(root, "*", "*", "*", id+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("会话日志路径不符：%v %v", paths, err)
	}
	return paths[0]
}

func checkConversationJournal(t *testing.T, dataDir, id string) {
	t.Helper()
	data, err := os.ReadFile(conversationLogPath(t, dataDir, id))
	if err != nil {
		t.Fatal(err)
	}
	const records = 8
	lines := bytes.Split(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n")), []byte("\n"))
	if len(lines) != records+1 || len(lines[records]) != 0 {
		t.Fatalf("会话日志应包含 %d 个完整记录：%s", records, data)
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
