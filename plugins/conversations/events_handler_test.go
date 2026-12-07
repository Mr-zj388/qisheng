package conversations

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestConversationSnapshotOmitsProviderData(t *testing.T) {
	h, current := newEventTestSession(t, io.Discard)
	item := &pendingItem{item: &commonv1.ConversationItem{
		Id: "thinking", ProviderData: &commonv1.ProviderData{Data: []byte("test-encrypted-reasoning")},
		Content: &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{}},
	}}
	item.text.WriteString("会话思考摘要")
	current.activeRun = &activeRun{
		id: "run", cursor: eventCursor{sequence: current.sequence, chunk: 2},
		output: &runOutput{items: []*pendingItem{item}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h.serveEvents(w, r, current); err != nil && r.Context().Err() == nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	body := getEventTestResponse(t, ctx, server.URL+"/events?after=1")
	defer func() { _ = body.Close() }()
	name, data := readTestEvent(t, bufio.NewReader(body))
	var record conversationsv1.ConversationEvent
	if err := protojson.Unmarshal([]byte(data), &record); err != nil {
		t.Fatal(err)
	}
	items := record.GetItemsSnapshot().GetItems()
	if name != "items_snapshot" || len(items) != 1 || items[0].GetThinking().GetText() != "会话思考摘要" ||
		items[0].GetProviderData() != nil {
		t.Fatal("快照应保留思考摘要并省略专有数据")
	}
}

func TestConversationReadReturnsCommittedStateDuringWrite(t *testing.T) {
	h, current := newEventTestSession(t, io.Discard)
	s := h.service
	s.models = noDefaultConversationModel{}
	written, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	s.writeRecord = func(path string, record *conversationsv1.ConversationEvent, create bool) (journalPosition, error) {
		position, err := appendRecord(path, record, create)
		close(written)
		<-proceed
		return position, err
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, err := s.getConversation(r.Context(), current)
		if err := writeData(w, http.StatusOK, result, err); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	var writeErr error
	go func() {
		writeErr = s.renameConversation(ctx, current, "新标题")
		close(done)
	}()
	defer func() {
		release()
		<-done
	}()
	select {
	case <-written:
	case <-ctx.Done():
		t.Fatal("等待会话日志提交超时")
	}
	read := func() *conversationsv1.GetConversationResponse {
		t.Helper()
		body := getEventTestResponse(t, ctx, server.URL)
		defer func() { _ = body.Close() }()
		var envelope struct{ Data json.RawMessage }
		if err := json.NewDecoder(body).Decode(&envelope); err != nil {
			t.Fatal(err)
		}
		var result conversationsv1.GetConversationResponse
		if err := protojson.Unmarshal(envelope.Data, &result); err != nil {
			t.Fatal(err)
		}
		return &result
	}
	if got := read(); got.GetLastSequence() != 1 || got.GetConversation().GetTitle() != "" {
		t.Fatalf("写入结束前应读到上一次提交：%v", got)
	}
	release()
	<-done
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if got := read(); got.GetLastSequence() != 2 || got.GetConversation().GetTitle() != "新标题" {
		t.Fatalf("写入完成后应读到新提交：%v", got)
	}
}

type noDefaultConversationModel struct{ modelsv1.ModelServiceClient }

func (noDefaultConversationModel) GetDefaultModel(context.Context, *modelsv1.GetDefaultModelRequest, ...grpc.CallOption) (*modelsv1.GetDefaultModelResponse, error) {
	return &modelsv1.GetDefaultModelResponse{}, nil
}

func TestConversationListChangesAfterIndexCommit(t *testing.T) {
	h, current := newEventTestSession(t, io.Discard)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		switch r.URL.Path {
		case "/events":
			err = h.serveListEvents(w, r)
		default:
			err = h.serveCollection(w, r)
		}
		if err != nil && r.Context().Err() == nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	body := getEventTestResponse(t, ctx, server.URL+"/events")
	defer func() { _ = body.Close() }()
	reader := bufio.NewReader(body)

	current.lockWrite()
	err := h.service.append(current, titleEvent("新的标题"), false)
	current.unlockWrite()
	if err != nil {
		t.Fatal(err)
	}
	assertIndexNotification(t, reader, conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_RENAMED)
	list := getEventTestResponse(t, ctx, server.URL+conversationsPath)
	data, err := io.ReadAll(list)
	_ = list.Close()
	if err != nil || !strings.Contains(string(data), "新的标题") {
		t.Fatalf("收到改名通知时列表应已更新：%s，%v", data, err)
	}

	// #63 将用自己的删除写入更新会话状态，这里直接沿索引提交路径保存该状态。
	current.lockWrite()
	current.state.DeletedAt = time.Now().UTC().Format(logTimeFormat)
	err = h.service.append(current, &conversationsv1.ConversationEvent{Type: "test_deleted"}, false)
	current.unlockWrite()
	if err != nil {
		t.Fatal(err)
	}
	assertIndexNotification(t, reader, conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_DELETED)
	list = getEventTestResponse(t, ctx, server.URL+conversationsPath)
	data, err = io.ReadAll(list)
	_ = list.Close()
	if err != nil || strings.Contains(string(data), "新的标题") {
		t.Fatalf("收到删除通知时列表应已移除会话：%s，%v", data, err)
	}
}

func TestConversationReplayHandsOffToLiveEvents(t *testing.T) {
	gate := &journalWarningGate{reached: make(chan struct{}), proceed: make(chan struct{})}
	h, current := newEventTestSession(t, gate)
	seedReplayJournal(t, h.service, current)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h.serveEvents(w, r, current); err != nil && r.Context().Err() == nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	defer gate.release()
	body := getEventTestResponse(t, ctx, server.URL+"/events?after=1")
	defer func() { _ = body.Close() }()
	select {
	case <-gate.reached:
	case <-ctx.Done():
		t.Fatalf("历史补发尚未读取到损坏行：%v", ctx.Err())
	}
	appended := make(chan error, 1)
	go func() {
		current.lockWrite()
		defer current.unlockWrite()
		appended <- h.service.append(current, titleEvent("实时事件"), false)
	}()
	select {
	case err := <-appended:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("历史补发读取被暂停时，新事件未能提交")
	}
	gate.release()
	reader := bufio.NewReader(body)
	for i, title := range []string{"历史事件", "实时事件", "后续事件"} {
		name, data := readTestEvent(t, reader)
		for name == "conversation_list_changed" {
			name, data = readTestEvent(t, reader)
		}
		var event conversationsv1.ConversationEvent
		if err := protojson.Unmarshal([]byte(data), &event); err != nil ||
			name != "title_set" || event.GetSequence() != int64(i+2) || event.GetTitleSet().GetTitle() != title {
			t.Fatalf("补发与实时衔接顺序不符：%s %s，%v", name, data, err)
		}
		if i == 1 {
			current.lockWrite()
			err := h.service.append(current, titleEvent("后续事件"), false)
			current.unlockWrite()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestConversationReplayStopsOnRequestCancellation(t *testing.T) {
	gate := &journalWarningGate{reached: make(chan struct{}), proceed: make(chan struct{})}
	h, current := newEventTestSession(t, gate)
	seedReplayJournal(t, h.service, current)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	defer gate.release()
	done := make(chan error, 1)
	go func() {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events?after=1", nil)
		done <- h.serveEvents(httptest.NewRecorder(), req, current)
	}()
	select {
	case <-gate.reached:
	case <-ctx.Done():
		t.Fatalf("历史补发尚未读取到损坏行：%v", ctx.Err())
	}
	cancel()
	gate.release()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || gate.warnings.Load() != 1 {
			t.Fatalf("取消后应停止读取日志，收到 %v，共 %d 条损坏行告警", err, gate.warnings.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消请求后历史补发仍未结束")
	}
}

func newEventTestSession(t *testing.T, log io.Writer) (*handler, *session) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, file := range []string{"migrations/0001_create_conversations.sql", "migrations/0002_create_run_checkpoints.sql"} {
		schema, err := migrations.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), string(schema)); err != nil {
			t.Fatal(err)
		}
	}
	s := &service{ctx: t.Context(), db: &sqlite.DB{Read: db, Write: db}, logger: slog.New(slog.NewTextHandler(log, nil)), writeRecord: appendRecord}
	t.Cleanup(s.indexWrites.Wait)
	current := &session{path: filepath.Join(t.TempDir(), "conversation.jsonl"), state: new(conversationsv1.Conversation)}
	metadata := &conversationsv1.ConversationMetadata{Id: "test-conversation"}
	current.lockWrite()
	err = s.appendJournal(current, &conversationsv1.ConversationEvent{
		Type: "metadata", Content: &conversationsv1.ConversationEvent_Metadata{Metadata: metadata},
	}, true)
	current.unlockWrite()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.flushIndex(current, false); err != nil {
		t.Fatal(err)
	}
	return &handler{service: s}, current
}

func seedReplayJournal(t *testing.T, s *service, current *session) {
	t.Helper()
	file, err := os.OpenFile(current.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.WriteString(file, "损坏一行\n损坏另一行\n")
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	current.lockWrite()
	err = s.appendJournal(current, titleEvent("历史事件"), false)
	current.unlockWrite()
	if err != nil {
		t.Fatal(err)
	}
}

type journalWarningGate struct {
	reached  chan struct{}
	proceed  chan struct{}
	warnings atomic.Int32
}

func (gate *journalWarningGate) Write(data []byte) (int, error) {
	if gate.warnings.Add(1) == 1 {
		close(gate.reached)
		<-gate.proceed
	}
	return len(data), nil
}

func (gate *journalWarningGate) release() {
	select {
	case <-gate.proceed:
	default:
		close(gate.proceed)
	}
}

func titleEvent(title string) *conversationsv1.ConversationEvent {
	return &conversationsv1.ConversationEvent{
		Type: "title_set", Content: &conversationsv1.ConversationEvent_TitleSet{TitleSet: &conversationsv1.TitleSet{Title: title}},
	}
}

func getEventTestResponse(t *testing.T, ctx context.Context, url string) io.ReadCloser {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(req) //egress:exempt 测试只访问本地 HTTP 处理器。
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		t.Fatalf("读取 %s 返回 %d", url, response.StatusCode)
	}
	return response.Body
}

func readTestEvent(t *testing.T, reader *bufio.Reader) (string, string) {
	t.Helper()
	var name string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		field, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), ": ")
		switch field {
		case "event":
			name = value
		case "data":
			return name, value
		}
	}
}

func assertIndexNotification(t *testing.T, reader *bufio.Reader, kind conversationsv1.ConversationListEventType) {
	t.Helper()
	name, data := readTestEvent(t, reader)
	var event conversationsv1.ConversationListEvent
	if err := protojson.Unmarshal([]byte(data), &event); err != nil ||
		name != "conversation_list_changed" || event.GetType() != kind || event.GetConversationId() != "test-conversation" {
		t.Fatalf("索引通知不符：%s %s，%v", name, data, err)
	}
}
