//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestConsoleConversationStop(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{
		Models: []string{"e2e-model"},
		Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{{Text: "保留这段"}, {Text: "不会到达", BeforeGate: "stop-tail"}}},
			{Chunks: []fakemodel.Chunk{{Text: "接着写完", BeforeGate: "continue-first"}}, FinishReason: "stop"},
			{Chunks: []fakemodel.Chunk{{Text: "停止后续写"}}, FinishReason: "stop"},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	canceled := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if r.Context().Err() == context.Canceled {
				canceled <- struct{}{}
			}
		}()
		fake.ServeHTTP(w, r)
	}))
	defer upstream.Close()

	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.registerModel(upstream.URL)
		path := api.create()
		api.json(http.MethodPost, path+"/continue", "", http.StatusConflict, nil)
		stream := api.subscribe(path)
		defer stream.close()

		runID := api.ask(path, "请写一段")
		waitForConversationDelta(t, stream, runID, "保留这段")
		api.json(http.MethodPost, path+"/continue", "", http.StatusConflict, nil)
		api.json(http.MethodPost, path+"/runs/"+uuid.NewString()+"/stop", "", http.StatusConflict, nil)
		api.json(http.MethodPost, path+"/runs/"+runID+"/stop", "", http.StatusOK, nil)
		partial := stream.until("item_completed").GetRun().GetItemCompleted()
		finished := stream.until("run_finished")
		if finished.GetRunId() != runID {
			t.Fatalf("停止返回了其他运行的终态：%v", finished)
		}
		select {
		case <-canceled:
		case <-ctx.Done():
			t.Fatal("闸门仍关闭时，上游请求没有因停止而取消")
		}
		assertConversationEnded(api, dataDir, path, runID, "保留这段",
			commonv1.RunStatus_RUN_STATUS_STOPPED, commonv1.IncompleteReason_INCOMPLETE_REASON_USER_STOPPED)
		if partial.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_USER_STOPPED {
			t.Fatalf("SSE 条目未标记为用户停止：%v", partial)
		}

		var snapshot conversationsv1.GetConversationResponse
		api.json(http.MethodGet, path, "", http.StatusOK, &snapshot)
		bound := snapshot.GetConversation().GetMetadata().GetInitialModel()
		modelPath := modelProvidersAPI + "/" + bound.GetProviderId() + "/models?modelId=e2e-model"
		api.json(http.MethodPut, modelPath, `{"name":"已绑定模型","isEnabled":true,"capabilityOverrides":{"thinking":{"levels":["high"]}}}`, http.StatusOK, nil)
		var alternative modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":"deepseek","baseUrl":%q}`, upstream.URL), http.StatusCreated, &alternative)
		newDefault, err := protojson.Marshal(&modelsv1.SetDefaultModelRequest{Ref: alternative.GetModel().GetRef()})
		if err != nil {
			t.Fatal(err)
		}
		api.json(http.MethodPut, defaultModelAPI, string(newDefault), http.StatusOK, nil)
		assertModelDefault(t, api, alternative.GetModel().GetRef())

		journalPath := conversationLogPath(t, dataDir, snapshot.GetConversation().GetMetadata().GetId())
		before, err := os.ReadFile(journalPath)
		if err != nil {
			t.Fatal(err)
		}
		// low 只由新的全局默认模型支持，不能用于旧会话。
		api.json(http.MethodPost, path+"/continue", `{"thinkingLevel":"low"}`, http.StatusUnprocessableEntity, nil)
		after, err := os.ReadFile(journalPath)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("被拒绝的继续请求改写了会话日志：%v", err)
		}

		continued := api.continueRun(path, `{"thinkingLevel":"high"}`)
		if continued == runID {
			t.Fatal("继续应创建新运行")
		}
		event := stream.until("run_started")
		started := event.GetRun().GetRunStarted()
		if event.GetRunId() != continued || !proto.Equal(started.GetModel(), bound) || started.GetThinkingLevel() != "high" {
			t.Fatalf("继续未使用绑定的模型和校验后的思考档位：%v", event)
		}
		api.json(http.MethodPost, path+"/runs/"+runID+"/stop", "", http.StatusConflict, nil)
		if !fake.ReleaseGate("continue-first") {
			t.Fatal("假模型找不到续写闸门")
		}
		api.waitForAnswer(path, "接着写完")
		api.waitForTitle(path, "停止后续写")
		requests := fake.Requests()
		if len(requests) != 3 {
			t.Fatalf("模型收到 %d 次请求，期望提问、继续和标题各一次", len(requests))
		}
		var continuedRequest struct{ Model string }
		if err := json.Unmarshal(requests[1].Body, &continuedRequest); err != nil || continuedRequest.Model != bound.GetModelId() {
			t.Fatalf("假模型收到的续写模型为 %q，期望 %q：%v", continuedRequest.Model, bound.GetModelId(), err)
		}
		messages := conversationModelMessages(t, requests[1].Body)
		want := []string{"user:请写一段", "assistant:保留这段", stoppedContext, "user:从中断处接着写"}
		if len(messages) == 0 || !slices.Equal(messages[1:], want) {
			t.Fatalf("继续使用的上下文不符：%v", messages)
		}
	})
}

func TestConsoleConversationStopKeepsThinkingReplay(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{
			{Fields: map[string]json.RawMessage{"reasoning_details": json.RawMessage(`[{"type":"reasoning.encrypted","data":"停止前密文"}]`)}},
			{Text: "开头"},
			{Fields: map[string]json.RawMessage{"reasoning_details": json.RawMessage(`[{"type":"reasoning.text","index":1,"text":"后到","signature":"停止前签名"}]`)}},
			{Text: "已保留"},
			{Text: "不应出现", BeforeGate: "stop-thinking-tail"},
		}},
		{Chunks: []fakemodel.Chunk{{Text: "接着完成"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "保留思考的会话"}}, FinishReason: "stop"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(fake)
	defer upstream.Close()

	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitForAdapter()
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":"openrouter","baseUrl":%q}`, upstream.URL), http.StatusCreated, nil)
		path := api.create()
		stream := api.subscribe(path)
		defer stream.close()
		runID := api.ask(path, "写一段可以停止的回答")
		waitForConversationDelta(t, stream, runID, "开头")
		waitForConversationDelta(t, stream, runID, "已保留")
		api.json(http.MethodPost, path+"/runs/"+runID+"/stop", "", http.StatusOK, nil)
		log, err := os.ReadFile(conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/")))
		if err != nil {
			t.Fatal(err)
		}
		var saved *commonv1.ConversationItem
		for line := range bytes.SplitSeq(log, []byte("\n")) {
			if len(line) == 0 {
				continue
			}
			var record conversationsv1.ConversationEvent
			if err := protojson.Unmarshal(line, &record); err != nil {
				t.Fatal(err)
			}
			if item := record.GetRun().GetItemCompleted(); record.GetRunId() == runID && item.GetThinking() != nil {
				saved = item
			}
		}
		if saved.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_USER_STOPPED || len(saved.GetProviderData().GetData()) == 0 {
			t.Fatalf("日志缺少含有专有数据的未完成思考：%v", saved)
		}
		for range 2 {
			item := stream.until("item_completed").GetRun().GetItemCompleted()
			if item.GetProviderData() != nil {
				t.Fatal("浏览器事件流包含专有数据")
			}
		}
		if finish := stream.until("run_finished").GetRun().GetRunFinished(); finish.GetStatus() != commonv1.RunStatus_RUN_STATUS_STOPPED {
			t.Fatalf("预期已停止：%v", finish)
		}
		api.continueRun(path, "")
		api.waitForAnswer(path, "接着完成")
		api.waitForTitle(path, "保留思考的会话")
		requests := fake.Requests()
		if len(requests) != 3 {
			t.Fatalf("模型收到 %d 次请求，期望提问、继续和标题各一次", len(requests))
		}
		var continued struct {
			Messages []struct {
				Role, Content string
				Details       []struct {
					Data, Signature, Text string
					Index                 int
				} `json:"reasoning_details"`
			}
		}
		if err := json.Unmarshal(requests[1].Body, &continued); err != nil {
			t.Fatal(err)
		}
		for _, message := range continued.Messages {
			if message.Role != "assistant" {
				continue
			}
			if message.Content != "开头已保留" || len(message.Details) != 2 ||
				message.Details[0].Data != "停止前密文" || message.Details[1].Signature != "停止前签名" ||
				message.Details[1].Index != 1 || message.Details[1].Text != "后到" {
				t.Fatalf("继续请求未保留完整的思考专有数据：%v", message)
			}
			return
		}
		t.Fatal("继续请求缺少已停止的助手消息")
	})
}

func conversationModelMessages(t *testing.T, data []byte) []string {
	t.Helper()
	var request struct {
		Messages []struct{ Role, Content string }
	}
	if err := json.Unmarshal(data, &request); err != nil {
		t.Fatal(err)
	}
	var messages []string
	for _, message := range request.Messages {
		messages = append(messages, message.Role+":"+message.Content)
	}
	return messages
}

const (
	stoppedContext     = "user:<turn_aborted>\nThe user interrupted the previous turn on purpose.\n</turn_aborted>"
	interruptedContext = "user:<turn_aborted>\nThe previous turn was interrupted because the process exited.\n</turn_aborted>"
)

func (a conversationRequests) continueRun(path, body string) string {
	a.t.Helper()
	var result conversationsv1.ContinueResponse
	a.json(http.MethodPost, path+"/continue", body, http.StatusAccepted, &result)
	if id, err := uuid.Parse(result.GetRunId()); err != nil || id.Version() != 7 || result.GetEventsUrl() != path+"/events" {
		a.t.Fatalf("继续未返回有效运行 ID 和事件地址：%v", &result)
	}
	return result.GetRunId()
}

func waitForConversationDelta(t *testing.T, stream *conversationStream, runID, text string) {
	t.Helper()
	delta := stream.until("item_delta")
	if delta.GetRunId() != runID || delta.GetRun().GetItemDelta().GetText() != text {
		t.Fatalf("运行 %s 的增量应为 %q，实际 %v", runID, text, delta)
	}
}

func assertConversationEnded(api conversationRequests, dataDir, path, runID, text string,
	status commonv1.RunStatus, reason commonv1.IncompleteReason) {
	api.t.Helper()
	var detail conversationsv1.GetConversationResponse
	api.json(http.MethodGet, path, "", http.StatusOK, &detail)
	items := detail.GetItems()
	if detail.GetActiveRunId() != "" || detail.GetLastRun().GetStatus() != status ||
		len(items) != 2 || items[1].GetStatus() != commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE ||
		items[1].GetIncompleteReason() != reason || items[1].GetMessage().GetContent()[0].GetText().GetText() != text {
		api.t.Fatalf("会话读取结果未保留正确的未完成回答及终态：%v", &detail)
	}
	data, err := os.ReadFile(conversationLogPath(api.t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/")))
	if err != nil {
		api.t.Fatal(err)
	}
	var events []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var event conversationsv1.ConversationEvent
		if err := protojson.Unmarshal([]byte(line), &event); err != nil {
			api.t.Fatal(err)
		}
		if event.GetRunId() != runID {
			continue
		}
		events = append(events, event.GetType())
		if item := event.GetRun().GetItemCompleted(); item != nil && !proto.Equal(item, items[1]) {
			api.t.Fatalf("落盘的未完成条目与接口不一致：%v，%v", item, items[1])
		}
		if finish := event.GetRun().GetRunFinished(); finish != nil && !proto.Equal(finish, detail.GetLastRun()) {
			api.t.Fatalf("落盘的终态与接口不一致：%v，%v", finish, detail.GetLastRun())
		}
	}
	if !slices.Equal(events, []string{"question", "run_started", "item_completed", "run_finished"}) {
		api.t.Fatalf("停止或恢复后的日志事件顺序不符：%v", events)
	}
}
