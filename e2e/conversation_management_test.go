//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestConsoleConversationTitles(t *testing.T) {
	const question = "甲乙丙丁戊己庚辛壬癸一二三四五六七八九十这里不显示"
	const fallback = "甲乙丙丁戊己庚辛壬癸一二三四五六七八九十"
	title := strings.Repeat("标题", 15)
	upstream := startFakeModelWithScript(t, fakemodel.Script{Responses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Text: "首轮回答", BeforeGate: "answer"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "第二个会话的回答"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "第三个会话的回答"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "改名后仍可提问"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "预先改名后可以提问"}}, FinishReason: "stop"},
	}, TitleResponses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Text: title + "多余文字", BeforeGate: "title"}}},
		{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusUnauthorized}},
		{Chunks: []fakemodel.Chunk{{Text: "不覆盖手动标题", BeforeGate: "renamed"}}},
	}})
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var renamed string
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		var bound modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(
			`{"name":"绑定模型","modelId":"e2e-model","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q}`, upstream),
			http.StatusCreated, &bound)
		api.json(http.MethodPut, modelProvidersAPI+"/"+bound.GetProvider().GetId()+"/models?modelId=e2e-model",
			`{"name":"绑定模型","isEnabled":true,"capabilityOverrides":{"maxOutputTokens":120}}`, http.StatusOK, nil)
		first := api.create()
		var next modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(
			`{"name":"另一模型","modelId":"next-model","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q}`, upstream),
			http.StatusCreated, &next)
		ref, err := protojson.Marshal(next.GetModel().GetRef())
		if err != nil {
			t.Fatal(err)
		}
		api.json(http.MethodPut, defaultModelAPI, `{"ref":`+string(ref)+`}`, http.StatusOK, nil)

		api.ask(first, "请给我一个例子")
		waitForUpstreamRequests(api, upstream, "", 1)
		api.json(http.MethodDelete, first, "", http.StatusConflict, nil)
		api.releaseGate(upstream, "answer")
		api.waitForAnswer(first, "首轮回答")
		requests := waitForUpstreamRequests(api, upstream, "?purpose=title", 1)
		var payload struct {
			Model               string
			Messages            []struct{ Role, Content string }
			MaxCompletionTokens int `json:"max_completion_tokens"`
		}
		if err := json.Unmarshal(requests[0], &payload); err != nil || payload.Model != "e2e-model" ||
			len(payload.Messages) != 2 || !strings.Contains(payload.Messages[0].Content, "标题") ||
			payload.Messages[1].Content != "请给我一个例子" || payload.MaxCompletionTokens != 120 {
			t.Fatalf("标题请求未遵循绑定模型、提问或输出上限：%s", requests[0])
		}
		api.releaseGate(upstream, "title")
		api.waitForTitle(first, title)

		second := api.create()
		api.ask(second, question)
		api.waitForTitle(second, fallback)

		renamed = api.create()
		api.ask(renamed, "生成期间改名")
		waitForUpstreamRequests(api, upstream, "?purpose=title", 3)
		api.json(http.MethodPatch, renamed, `{"title":"用户确定的标题"}`, http.StatusOK, nil)
		api.releaseGate(upstream, "renamed")
		api.ask(renamed, "检查后续轮次")
		api.waitForAnswer(renamed, "改名后仍可提问")

		preNamed := api.create()
		api.json(http.MethodPatch, preNamed, `{"title":"提前改名"}`, http.StatusOK, nil)
		api.ask(preNamed, "首轮之前就改名")
		api.waitForAnswer(preNamed, "预先改名后可以提问")
		api.waitForTitle(preNamed, "提前改名")
	})
	status, body, err := request(t.Context(), http.DefaultClient, http.MethodGet, upstream+"/__fakemodel/requests?purpose=title")
	var requests []json.RawMessage
	if err != nil || status != http.StatusOK || json.Unmarshal(body, &requests) != nil || len(requests) != 3 {
		t.Fatalf("用户改名后模型收到了额外请求：HTTP %d，%s，%v", status, body, err)
	}
	log, err := os.ReadFile(conversationLogPath(t, dataDir, path.Base(renamed)))
	if err != nil || bytes.Count(log, []byte(`"type":"title_set"`)) != 1 || !bytes.Contains(log, []byte(`"source":"TITLE_SOURCE_USER"`)) {
		t.Fatalf("并发改名应只留下用户标题事件：%s，%v", log, err)
	}
}

func TestConversationTitleFallsBackWhenCircuitIsOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream := &reliabilityProvider{respond: func(attempt int32, stream modelsv1.Provider_ChatServer) error {
			if attempt <= 5 {
				return sendModelResult(stream, &commonv1.RunError{Code: "MODEL_SERVER_ERROR", Retryable: true})
			}
			return sendModelResult(stream, nil)
		}}
		api := startReliabilityPlugins(t, upstream)
		model := api.register(t, "")
		for range 5 {
			api.chat(t.Context(), model)
		}
		api.assertCircuitState(t, modelsv1.CircuitState_CIRCUIT_STATE_OPEN)
		path, _ := api.ask(t)
		synctest.Wait()
		result := api.get(t, path)
		if result.GetLastRun().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED ||
			result.GetConversation().GetTitle() != "验证重试" || upstream.requests.Load() != 6 || upstream.titleRequests.Load() != 0 {
			t.Fatalf("熔断期间用户回答应完成，后台标题应回退，共请求 %d 次：%v", upstream.requests.Load(), result)
		}
	})
}

func TestConsoleConversationIndexRebuild(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	files := filepath.Join(dataDir, "plugins", "conversations", "files")
	projectID := seedProjectConversation(t, files)
	upstream := startFakeModelWithScript(t, fakemodel.Script{Responses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Text: "重建后仍能阅读"}}, FinishReason: "stop"},
	}})
	var active, archived, journal string
	var before conversationsv1.ListConversationsResponse
	var detail, archivedDetail conversationsv1.GetConversationResponse
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.registerModel(upstream)
		active = api.create()
		archived = api.create()
		list := api.openEvents(conversationsAPI+"/events", "")
		defer list.close()
		for _, body := range []string{`{"title":" "}`, `{"title":"跨\n行"}`, fmt.Sprintf(`{"title":%q}`, strings.Repeat("过", 31))} {
			api.json(http.MethodPatch, active, body, http.StatusUnprocessableEntity, nil)
		}
		api.json(http.MethodPatch, active, `{"title":8}`, http.StatusBadRequest, nil)
		api.json(http.MethodPatch, active, `{"title":"  重建测试  "}`, http.StatusOK, nil)
		waitForListChange(list, path.Base(active), conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_RENAMED)

		api.ask(active, "请保存日志")
		api.waitForAnswer(active, "重建后仍能阅读")
		api.json(http.MethodGet, active, "", http.StatusOK, &detail)
		api.json(http.MethodGet, archived, "", http.StatusOK, &archivedDetail)
		waitForListRunCompletion(list, path.Base(active))
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &before)
		if len(before.GetItems()) != 3 || before.GetItems()[0].GetMetadata().GetId() != path.Base(active) ||
			before.GetItems()[2].GetMetadata().GetId() != projectID || before.GetItems()[2].GetMetadata().GetProjectId() != "project-fixture" ||
			before.GetItems()[2].GetMetadata().GetProjectDirectory() != `C:\example` ||
			detail.GetConversation().GetTitle() != "重建测试" {
			t.Fatalf("重建前的排序、标题或项目字段不符：%v", &before)
		}
		api.json(http.MethodDelete, archived, "", http.StatusOK, nil)
		waitForListChange(list, path.Base(archived), conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_DELETED)
		api.json(http.MethodGet, archived, "", http.StatusNotFound, nil)
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &before)
		if len(before.GetItems()) != 2 {
			t.Fatalf("归档会话仍在列表：%v", &before)
		}
		journal = conversationLogPath(t, dataDir, path.Base(active))
		if paths, err := filepath.Glob(filepath.Join(files, "sessions", "*", "*", "*", path.Base(archived)+".jsonl")); err != nil || len(paths) != 0 {
			t.Fatalf("归档后原位置仍有会话日志：%v，%v", paths, err)
		}
		found := false
		if err := filepath.WalkDir(filepath.Join(files, "archived_sessions"), func(_ string, entry fs.DirEntry, err error) error {
			if err == nil && entry.Name() == path.Base(archived)+".jsonl" {
				found = true
			}
			return err
		}); err != nil || !found {
			t.Fatalf("归档目录缺少被删除的会话日志：%v", err)
		}
	})

	file, err := os.OpenFile(journal, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = file.WriteString(`{"type":`)
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("写入损坏的末尾行：%v，%v", err, closeErr)
	}
	if err := os.Remove(filepath.Join(dataDir, "plugins", "conversations", "conversations.db")); err != nil {
		t.Fatal(err)
	}

	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		var after conversationsv1.ListConversationsResponse
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &after)
		var rebuilt conversationsv1.GetConversationResponse
		api.json(http.MethodGet, active, "", http.StatusOK, &rebuilt)
		if !proto.Equal(&before, &after) {
			t.Fatalf("重建后列表变化：%v", &after)
		}
		assertRebuiltConversation(t, &detail, &rebuilt)
		replay := api.openEvents(active+"/events", "1")
		defer replay.close()
		if got := replay.until("run_finished").GetRun().GetRunFinished().GetStatus(); got != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("重建后运行终态无法回放：%v", got)
		}
		api.json(http.MethodGet, archived, "", http.StatusNotFound, nil)
		list := api.openEvents(conversationsAPI+"/events", "")
		defer list.close()
		api.json(http.MethodPost, archived+"/restore", "", http.StatusOK, nil)
		waitForListChange(list, path.Base(archived), conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_CREATED)
		api.json(http.MethodGet, archived, "", http.StatusOK, &rebuilt)
		assertRebuiltConversation(t, &archivedDetail, &rebuilt)
		conversationLogPath(t, dataDir, path.Base(archived))
		status, downloaded := api.send(http.MethodGet, active+"/export", "")
		expected, err := os.ReadFile(journal)
		if status != http.StatusOK || err != nil || !bytes.Equal(downloaded, expected) {
			t.Fatalf("下载与原日志内容不一致：HTTP %d，%v", status, err)
		}
	})
	logs, err := filepath.Glob(filepath.Join(dataDir, "logs", "qisheng-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range logs {
		content := readConsoleLog(t, file)
		if strings.Contains(content, `"level":"WARN","msg":"跳过无法解析的会话日志行"`) && strings.Contains(content, filepath.Base(journal)) {
			return
		}
	}
	t.Fatal("未记录跳过损坏日志行的警告")
}

func TestConsoleConversationArchiveWithLaggingIndex(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	files := filepath.Join(dataDir, "plugins", "conversations", "files")
	var archived, original string
	var detail conversationsv1.GetConversationResponse
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		archived = api.create()
		original = conversationLogPath(t, dataDir, path.Base(archived))
		api.json(http.MethodGet, archived, "", http.StatusOK, &detail)
		var list conversationsv1.ListConversationsResponse
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &list)
		if len(list.GetItems()) != 1 || list.GetItems()[0].GetMetadata().GetId() != path.Base(archived) {
			t.Fatalf("移动文件前索引中应有该会话：%v", &list)
		}
	})
	// 模拟文件已移动、进程在 SQLite 提交前退出。沿用原数据库和日志序号。
	relative, err := filepath.Rel(files, original)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(files, "archived_sessions", "2026-12-01T02-03-04.567Z_"+path.Base(archived), relative)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(original, target); err != nil {
		t.Fatal(err)
	}
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		var list conversationsv1.ListConversationsResponse
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &list)
		if len(list.GetItems()) != 0 {
			t.Fatalf("归档位置应覆盖旧索引：%v", &list)
		}
		api.json(http.MethodGet, archived, "", http.StatusNotFound, nil)
		events := api.openEvents(conversationsAPI+"/events", "")
		defer events.close()
		api.json(http.MethodPost, archived+"/restore", "", http.StatusOK, nil)
		waitForListChange(events, path.Base(archived), conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_CREATED)
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &list)
		var restored conversationsv1.GetConversationResponse
		api.json(http.MethodGet, archived, "", http.StatusOK, &restored)
		if len(list.GetItems()) != 1 {
			t.Fatalf("撤销未恢复原索引条目：%v", &list)
		}
		assertRebuiltConversation(t, &detail, &restored)
		if _, err := os.Stat(original); err != nil {
			t.Fatal(err)
		}
	})
}

func assertRebuiltConversation(t *testing.T, before, after *conversationsv1.GetConversationResponse) {
	t.Helper()
	if before.GetViewRevision() == "" || after.GetViewRevision() == "" || before.GetViewRevision() == after.GetViewRevision() {
		t.Fatalf("重启后应签发新的视图修订号，重启前 %q，重启后 %q", before.GetViewRevision(), after.GetViewRevision())
	}
	want := proto.CloneOf(before)
	want.ViewRevision = after.GetViewRevision()
	if !proto.Equal(want, after) {
		t.Fatalf("重启后会话持久详情变化，期望 %v，实际 %v", want, after)
	}
}

func TestConsoleConversationArchiveRetriesIndex(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		session := api.create()
		id := path.Base(session)
		events := api.openEvents(conversationsAPI+"/events", "")
		defer events.close()
		db, err := sql.Open("sqlite", filepath.Join(dataDir, "plugins", "conversations", "conversations.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			_, _ = db.Exec("DROP TRIGGER IF EXISTS reject_archive_index")
			_ = db.Close()
		}()
		// 只注入索引写入失败，状态经详情、列表和 SSE 验证。
		const reject = `CREATE TRIGGER reject_archive_index BEFORE UPDATE OF deleted_at ON conversations
			WHEN NEW.deleted_at IS NOT OLD.deleted_at BEGIN SELECT RAISE(ABORT, 'test archive index'); END`
		if _, err := db.ExecContext(ctx, reject); err != nil {
			t.Fatal(err)
		}
		api.json(http.MethodDelete, session, "", http.StatusOK, nil)
		api.json(http.MethodGet, session, "", http.StatusNotFound, nil)
		waitForArchiveIndexRetry(t, ctx, dataDir, id)
		if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_archive_index"); err != nil {
			t.Fatal(err)
		}
		waitForListChange(events, id, conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_DELETED)
		var list conversationsv1.ListConversationsResponse
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &list)
		if len(list.GetItems()) != 0 {
			t.Fatalf("重试成功后列表仍显示已归档会话：%v", &list)
		}
		if _, err := db.ExecContext(ctx, reject); err != nil {
			t.Fatal(err)
		}
		api.json(http.MethodPost, session+"/restore", "", http.StatusOK, nil)
		waitForListChange(events, id, conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_INDEX_SYNC_FAILED)
		api.json(http.MethodGet, session, "", http.StatusOK, nil)
		if _, err := db.ExecContext(ctx, "DROP TRIGGER reject_archive_index"); err != nil {
			t.Fatal(err)
		}
		api.json(http.MethodPost, session+"/restore", "", http.StatusOK, nil)
		waitForListChange(events, id, conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_CREATED)
	})
}

func waitForArchiveIndexRetry(t *testing.T, ctx context.Context, dataDir, id string) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		logs, err := filepath.Glob(filepath.Join(dataDir, "logs", "qisheng-*.log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range logs {
			for line := range strings.SplitSeq(readConsoleLog(t, file), "\n") {
				if strings.Contains(line, "归档索引更新失败，准备重试") && strings.Contains(line, id) {
					return
				}
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("未观察到归档索引写入失败及重试")
		}
	}
}

func seedProjectConversation(t *testing.T, files string) string {
	t.Helper()
	id := uuid.NewString()
	dir := filepath.Join(files, "sessions", "2026", "01", "01")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	line := fmt.Sprintf(`{"version":1,"at":"2026-01-01T00:00:00.000Z","sequence":"1","id":%q,"type":"metadata","metadata":{"id":%q,"type":"CONVERSATION_TYPE_PROJECT","projectId":"project-fixture","projectDirectory":"C:\\example"}}`, uuid.NewString(), id)
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return id
}

func (a conversationRequests) waitForTitle(path, title string) {
	a.t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		var result conversationsv1.GetConversationResponse
		a.json(http.MethodGet, path, "", http.StatusOK, &result)
		if actual := result.GetConversation().GetTitle(); actual != "" {
			if actual != title {
				a.t.Fatalf("会话标题为 %q，期望 %q", actual, title)
			}
			return
		}
		select {
		case <-tick.C:
		case <-a.ctx.Done():
			a.t.Fatalf("未读到会话标题 %q，实际 %q", title, result.GetConversation().GetTitle())
		}
	}
}

func waitForUpstreamRequests(api conversationRequests, upstream, query string, count int) []json.RawMessage {
	api.t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		status, body, err := request(api.ctx, api.client, http.MethodGet, upstream+"/__fakemodel/requests"+query)
		var requests []json.RawMessage
		if err != nil || status != http.StatusOK || json.Unmarshal(body, &requests) != nil || len(requests) > count {
			api.t.Fatalf("假模型请求数量不符，期望 %d，实际 %d，HTTP %d：%v", count, len(requests), status, err)
		}
		if len(requests) == count {
			return requests
		}
		select {
		case <-tick.C:
		case <-api.ctx.Done():
			api.t.Fatalf("假模型未收到 %d 次请求", count)
		}
	}
}

func waitForListChange(stream *conversationStream, id string, kind conversationsv1.ConversationListEventType) {
	stream.t.Helper()
	for {
		_, name, data := stream.frame()
		var event conversationsv1.ConversationListEvent
		if name == "conversation_list_changed" && protojson.Unmarshal([]byte(data), &event) == nil &&
			event.GetConversationId() == id && event.GetType() == kind {
			return
		}
	}
}

func waitForListRunCompletion(stream *conversationStream, id string) {
	stream.t.Helper()
	for {
		_, name, data := stream.frame()
		var event conversationsv1.ConversationListEvent
		if name == "conversation_list_changed" && protojson.Unmarshal([]byte(data), &event) == nil &&
			event.GetConversationId() == id && event.GetRunStatus() == commonv1.RunStatus_RUN_STATUS_COMPLETED {
			return
		}
	}
}
