//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestConsoleConversationResume(t *testing.T) {
	testConversationEvents(t, []fakemodel.Response{{FinishReason: "stop", Chunks: []fakemodel.Chunk{
		{Text: "首段", BeforeGate: "first"},
		{Text: "中段", BeforeGate: "middle"},
		{Text: "末段", BeforeGate: "tail"},
	}}}, func(api conversationRequests, upstream, path string) {
		const global = conversationsAPI + "/events"
		api.json(http.MethodPost, global, "", http.StatusMethodNotAllowed, nil)
		api.json(http.MethodGet, path+"/events?after=1.0", "", http.StatusUnprocessableEntity, nil)
		list := api.openEvents(global, "")
		defer list.close()
		var created conversationsv1.CreateConversationResponse
		api.json(http.MethodPost, conversationsAPI, "", http.StatusCreated, &created)
		assertListEvent(t, list, created.GetConversation().GetMetadata().GetId(), "", commonv1.RunStatus_RUN_STATUS_UNSPECIFIED)

		stream := api.subscribe(path)
		defer stream.close()
		run := api.ask(path, "请分三段回答")
		question := stream.until("question")
		questionID := stream.id
		_, logged := api.waitForModelRequest(upstream, 1)
		if last := logged[len(logged)-1]; last.GetType() != "run_started" || last.GetRunId() != run {
			t.Fatalf("模型请求入口应已看到运行开始日志：%v", last)
		}
		conversationID := strings.TrimPrefix(path, conversationsAPI+"/")
		assertListEvent(t, list, conversationID, run, commonv1.RunStatus_RUN_STATUS_QUEUED)
		assertListEvent(t, list, conversationID, run, commonv1.RunStatus_RUN_STATUS_RUNNING)
		api.releaseGate(upstream, "first")
		prefix := stream.until("item_delta").GetRun().GetItemDelta().GetText()
		firstID := stream.id
		stream.close()
		observer := api.openEvents(path+"/events?after="+questionID, "")
		defer observer.close()
		if event := observer.next(); event.GetType() != "run_started" || event.GetSequence() <= question.GetSequence() {
			t.Fatalf("首次连接应先补发读取会话后写入的运行开始事件：%v", event)
		}
		if event := observer.next(); snapshotText(event) != prefix {
			t.Fatalf("加入正在运行的会话时未获得当前内容：%v", event)
		}
		api.json(http.MethodPost, conversationsAPI, "", http.StatusCreated, &created)
		if id, name, data := observer.frame(); id != firstID || name != "conversation_list_changed" ||
			!strings.Contains(data, created.GetConversation().GetMetadata().GetId()) {
			t.Fatalf("详情的列表通知改变了续传游标或缺少新会话：%q %q %s", id, name, data)
		}
		assertListEvent(t, list, created.GetConversation().GetMetadata().GetId(), "", commonv1.RunStatus_RUN_STATUS_UNSPECIFIED)
		api.releaseGate(upstream, "middle")
		middle := observer.next().GetRun().GetItemDelta().GetText()
		if middle != "中段" {
			t.Fatalf("观察窗口未收到中段：%q", middle)
		}

		// 请求头优先于首次打开页面留下的查询游标。
		resumed := api.openEvents(path+"/events?after="+questionID, firstID)
		defer resumed.close()
		caughtUp := resumed.next().GetRun().GetItemDelta().GetText()
		if caughtUp != middle || resumed.id != observer.id {
			t.Fatalf("断点后应只补发中段：%q，ID %q", caughtUp, resumed.id)
		}
		api.releaseGate(upstream, "tail")
		tail := resumed.next().GetRun().GetItemDelta().GetText()
		finished := resumed.next().GetRun().GetItemCompleted()
		if want := prefix + caughtUp + tail; want != "首段中段末段" || itemText(finished) != want {
			t.Fatalf("拼接后的文本与完成条目不一致：%q", want)
		}
		if record := resumed.next(); record.GetRun().GetRunFinished().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("没有收到运行完成事件：%v", record)
		}
		assertListEvent(t, list, conversationID, run, commonv1.RunStatus_RUN_STATUS_COMPLETED)
		fromLog := api.openEvents(path+"/events", firstID)
		defer fromLog.close()
		if record := fromLog.next(); record.GetType() != "item_completed" || itemText(record.GetRun().GetItemCompleted()) != "首段中段末段" {
			t.Fatalf("运行结束后应直接从日志补发完整条目：%v", record)
		}
		fromLog.until("run_finished")
	})
}

func TestConsoleConversationExpiredCursor(t *testing.T) {
	for _, tc := range []struct {
		name     string
		size     int
		n        int
		thinking bool
	}{
		{name: "条数达到上限", size: 1, n: 8192},
		{name: "字节数达到上限", size: 640 << 10, n: 7},
		{name: "思考条目超过条数上限", size: 1, n: 8192, thinking: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			makeChunk := func(text string) fakemodel.Chunk {
				if tc.thinking {
					return fakemodel.Chunk{Reasoning: text}
				}
				return fakemodel.Chunk{Text: text}
			}
			chunks := []fakemodel.Chunk{makeChunk("开头")}
			chunks[0].BeforeGate = "first"
			chunk := strings.Repeat("x", tc.size)
			for range tc.n {
				chunks = append(chunks, makeChunk(chunk))
			}
			chunks[1].BeforeGate = "bulk"
			tail := makeChunk("结尾")
			tail.BeforeGate = "tail"
			if tc.thinking {
				tail.Fields = map[string]json.RawMessage{
					"reasoning_details": json.RawMessage(`[{"type":"reasoning.encrypted","data":"尾段密文"}]`),
				}
			}
			chunks = append(chunks, makeChunk("闸门之前"), tail)
			current := "开头" + strings.Repeat(chunk, tc.n) + "闸门之前"
			testConversationEvents(t, []fakemodel.Response{{Chunks: chunks, FinishReason: "stop"}}, func(api conversationRequests, upstream, path string) {
				stream := api.subscribe(path)
				defer stream.close()
				run := api.ask(path, "请生成长回答")
				api.releaseGate(upstream, "first")
				first := stream.until("item_delta").GetRun().GetItemDelta()
				if first.GetText()+first.GetThinking() != "开头" || len(first.GetProviderDataDelta()) != 0 {
					t.Fatalf("首段内容或专有数据不符：%v", first)
				}
				cursor := stream.id
				stream.close()
				api.releaseGate(upstream, "bulk")

				waitForItemsSnapshot(api, path, current)
				resumed := api.openEvents(path+"/events", cursor)
				defer resumed.close()
				snapshot := resumed.next()
				if snapshot.GetRunId() != run || snapshotText(snapshot) != current {
					t.Fatalf("过期游标应先补发完整的未完成条目，收到 %s，共 %d 字节", snapshot.GetType(), len(snapshotText(snapshot)))
				}
				item := snapshot.GetItemsSnapshot().GetItems()[0]
				if item.GetId() != first.GetItemId() || (item.GetThinking() != nil) != tc.thinking || item.GetProviderData() != nil {
					t.Fatal("快照应保留原条目的 ID 与类型，并省略专有数据")
				}
				api.releaseGate(upstream, "tail")
				tail := resumed.next().GetRun().GetItemDelta()
				completed := resumed.next().GetRun().GetItemCompleted()
				if tail.GetItemId() != item.GetId() || tail.GetText()+tail.GetThinking() != "结尾" ||
					len(tail.GetProviderDataDelta()) != 0 || completed.GetProviderData() != nil ||
					completed.GetId() != item.GetId() || itemText(completed) != current+"结尾" {
					t.Fatalf("快照后的增量或完成条目不符，完成条目共 %d 字节", len(itemText(completed)))
				}
				resumed.until("run_finished")
			})
		})
	}
}

func TestConsoleConversationResumeAfterItemInvalidation(t *testing.T) {
	const bulkCount = 8193
	chunks := []fakemodel.Chunk{{Text: "作废开头", BeforeGate: "first"}}
	for range bulkCount {
		chunks = append(chunks, fakemodel.Chunk{Text: "x"})
	}
	chunks[1].BeforeGate = "bulk"
	chunks = append(chunks, fakemodel.Chunk{Text: "作废尾段", BeforeGate: "disconnect"})
	const final = "重试后的完整回答"
	testConversationEvents(t, []fakemodel.Response{
		{Chunks: chunks, Fault: &fakemodel.Fault{Kind: fakemodel.FaultDisconnect, AfterChunks: len(chunks)}},
		{Chunks: []fakemodel.Chunk{{Text: final, BeforeGate: "retry"}}, FinishReason: "stop"},
	}, func(api conversationRequests, upstream, path string) {
		initial := api.subscribe(path)
		api.ask(path, "请在上游断流后重试")
		api.releaseGate(upstream, "first")
		discarded := initial.until("item_delta").GetRun().GetItemDelta()
		expiredCursor := initial.id
		initial.close()
		api.releaseGate(upstream, "bulk")
		want := "作废开头" + strings.Repeat("x", bulkCount)
		waitForItemsSnapshot(api, path, want)

		observer := api.subscribe(path)
		defer observer.close()
		if snapshot := observer.next(); snapshotText(snapshot) != want {
			t.Fatalf("断流前应已收到当前回答，共 %d 字节", len(snapshotText(snapshot)))
		}
		retainedCursor := observer.id
		api.releaseGate(upstream, "disconnect")
		if delta := observer.next().GetRun().GetItemDelta(); delta.GetText() != "作废尾段" {
			t.Fatalf("实时订阅未收到断流前的最后增量：%v", delta)
		}
		observer.until("retry_scheduled")

		expired := api.openEvents(path+"/events", expiredCursor)
		defer expired.close()
		retained := api.openEvents(path+"/events", retainedCursor)
		defer retained.close()
		for _, stream := range []*conversationStream{expired, retained} {
			if event := stream.next(); event.GetRun().GetItemInvalidated().GetItemId() != discarded.GetItemId() {
				t.Fatalf("续传应先收到作废事件，收到 %s，ID %s", event.GetType(), stream.id)
			}
			if retry := stream.next().GetRun().GetRetryScheduled(); retry.GetAttempt() != 1 || retry.GetMaxAttempts() != 5 {
				t.Fatalf("续传重试进度不符：%v", retry)
			}
		}
		snapshot := expired.next().GetItemsSnapshot()
		if snapshot == nil || len(snapshot.GetItems()) != 0 || snapshot.GetActiveRetry().GetAttempt() != 1 {
			t.Fatal("过期游标的快照应保留重试进度，且没有已作废条目")
		}
		api.releaseGate(upstream, "retry")
		for _, stream := range []*conversationStream{expired, retained} {
			if started := stream.next(); started.GetType() != "item_started" {
				t.Fatalf("作废后应从新条目开始出流，收到 %s，ID %s", started.GetType(), stream.id)
			}
			if delta := stream.next().GetRun().GetItemDelta(); delta.GetText() != final || delta.GetItemId() == discarded.GetItemId() {
				t.Fatalf("续传收到错误的重试增量：%v", delta)
			}
			if completed := stream.next().GetRun().GetItemCompleted(); itemText(completed) != final {
				t.Fatal("完成条目应只有重试后的回答")
			}
			stream.until("run_finished")
		}
	})
}

func waitForItemsSnapshot(api conversationRequests, path, want string) {
	api.t.Helper()
	ctx, cancel := context.WithTimeout(api.ctx, 8*time.Second)
	defer cancel()
	api.ctx = ctx
	var lastType string
	var lastBytes int
	for {
		observer, err := api.tryOpenEvents(path+"/events", "")
		if err == nil {
			var name, data string
			_, name, data, err = observer.readFrame()
			observer.close()
			if err == nil {
				var event conversationsv1.ConversationEvent
				if err := protojson.Unmarshal([]byte(data), &event); err != nil {
					api.t.Fatalf("等待快照时收到无法解析的 %s 事件：%v", name, err)
				}
				content := snapshotText(&event)
				lastType, lastBytes = name, len(content)
				if content == want {
					return
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			api.t.Fatalf("读取会话快照失败：%v，最后事件 %q，共 %d 字节", err, lastType, lastBytes)
		}
		select {
		case <-ctx.Done():
			api.t.Fatalf("等待 %d 字节会话快照超时，最后事件 %q，共 %d 字节：%v", len(want), lastType, lastBytes, ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func testConversationEvents(t *testing.T, responses []fakemodel.Response, verify func(conversationRequests, string, string)) {
	t.Helper()
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		var result conversationsv1.CreateConversationResponse
		api.json(http.MethodPost, conversationsAPI, "", http.StatusCreated, &result)
		id := result.GetConversation().GetMetadata().GetId()
		upstream := startFakeModelWithScript(t, fakemodel.Script{
			Models: []string{"e2e-model"}, SnapshotFile: conversationLogPath(t, dataDir, id),
			Responses: responses,
		})
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(
			`{"name":"假模型","modelId":"e2e-model","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q}`, upstream,
		), http.StatusCreated, nil)
		verify(api, upstream, conversationsAPI+"/"+id)
	})
}

func assertListEvent(t *testing.T, stream *conversationStream, conversationID, runID string, status commonv1.RunStatus) {
	t.Helper()
	id, name, data := stream.frame()
	var event conversationsv1.ConversationListEvent
	kind := conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_RUN_STATUS_CHANGED
	if runID == "" {
		kind = conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_CREATED
	}
	if err := protojson.Unmarshal([]byte(data), &event); err != nil || id != "" || name != "conversation_list_changed" ||
		event.GetType() != kind || event.GetConversationId() != conversationID || event.GetRunId() != runID || event.GetRunStatus() != status {
		t.Fatalf("全局会话事件不符：%s %s %s，%v", id, name, data, err)
	}
}

func snapshotText(event *conversationsv1.ConversationEvent) string {
	items := event.GetItemsSnapshot().GetItems()
	if len(items) != 1 {
		return ""
	}
	return itemText(items[0])
}

func itemText(item *commonv1.ConversationItem) string {
	if thinking := item.GetThinking(); thinking != nil {
		return thinking.GetText()
	}
	content := item.GetMessage().GetContent()
	if len(content) != 1 {
		return ""
	}
	return content[0].GetText().GetText()
}
