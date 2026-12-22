package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/modeltest"
	"github.com/Mr-zj388/qisheng/plugins/agents"
	"github.com/Mr-zj388/qisheng/plugins/conversations"
	"github.com/Mr-zj388/qisheng/plugins/exa"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/plugins/mcp"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/projects"
	"github.com/Mr-zj388/qisheng/plugins/tools"
	"github.com/Mr-zj388/qisheng/plugins/web"
	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--mcp-fixture" {
		runStdioFixture()
	}
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"agents":        func(json.RawMessage) (sdk.Plugin, error) { return agents.New("0.0.0"), nil },
		"conversations": func(json.RawMessage) (sdk.Plugin, error) { return conversations.New("0.0.0"), nil },
		"exa":           func(json.RawMessage) (sdk.Plugin, error) { return exa.New("0.0.0"), nil },
		"llmapi":        func(json.RawMessage) (sdk.Plugin, error) { return llmapi.New("0.0.0"), nil },
		"mcp":           func(json.RawMessage) (sdk.Plugin, error) { return mcp.New("0.0.0"), nil },
		"mcp-paused":    newPausedMCP,
		"models":        func(json.RawMessage) (sdk.Plugin, error) { return models.New("0.0.0"), nil },
		"projects":      func(json.RawMessage) (sdk.Plugin, error) { return projects.New("0.0.0"), nil },
		"tools":         func(json.RawMessage) (sdk.Plugin, error) { return tools.New("0.0.0"), nil },
		"web":           func(json.RawMessage) (sdk.Plugin, error) { return web.New("0.0.0"), nil },
	})
}

func TestConversationRetainsRequesterForRetryWhileCircuitIsOpen(t *testing.T) {
	const circuitFailures = 5 // 模型契约规定连续五次可重试失败后打开熔断。
	const answer = "后台流式回答"
	failure := fakemodel.Response{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusBadGateway}}
	script := fakemodel.Script{Models: []string{"demo"}}
	for range circuitFailures + 1 {
		script.Responses = append(script.Responses, failure)
	}
	script.Responses = append(script.Responses, fakemodel.Response{
		Chunks: []fakemodel.Chunk{{Text: answer}}, FinishReason: "stop",
	})
	fake, err := fakemodel.New(script, nil)
	if err != nil {
		t.Fatal(err)
	}
	allowFailure := make(chan struct{})
	var chatRequests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/completions" && chatRequests.Add(1) == circuitFailures+1 {
			// 在原提问结束后才返回第一个用户请求的失败，确保重试需要长期句柄。
			select {
			case <-allowFailure:
			case <-r.Context().Done():
				return
			}
		}
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	caller := &modeltest.Caller{}
	options := plugintest.Options{CriticalPluginIDs: []string{
		"storage", "secrets", "egress", "agents", "conversations", "llmapi", "models", "projects", "server",
	}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), plugintest.NewSecrets(), plugintest.NewEgress(),
		plugintest.WithHelper("tools", nil), plugintest.WithHelper("agents", nil), plugintest.WithHelper("conversations", nil), plugintest.WithHelper("llmapi", nil),
		plugintest.WithHelper("models", nil), plugintest.WithHelper("projects", nil), caller); err != nil {
		t.Fatal(err)
	}
	chat := &modelsv1.ChatRequest{Model: caller.Register(t, upstream.URL)}
	for range circuitFailures {
		finished, _ := caller.Chat(t, chat)
		if code := finished.GetError().GetCode(); code != "MODEL_SERVER_ERROR" {
			t.Fatalf("预热请求应收到上游服务错误：%v", finished)
		}
	}
	if finished, _ := caller.Chat(t, chat); finished.GetError().GetCode() != "MODEL_CIRCUIT_OPEN" ||
		chatRequests.Load() != circuitFailures {
		t.Fatalf("打开熔断后应阻止系统请求出网：%v，请求数 %d", finished, chatRequests.Load())
	}

	route := caller.Route(t, "conversations")
	var created conversationsv1.CreateConversationResponse
	postConversation(t, caller, route, "/api/conversations", "{}", http.StatusCreated, &created)
	path := "/api/conversations/" + created.GetConversation().GetMetadata().GetId()
	var ask conversationsv1.AskResponse
	postConversation(t, caller, route, path+"/ask", `{"text":"请继续后台会话"}`, http.StatusAccepted, &ask)

	// 先订阅实时事件，再允许模型失败并重试。
	sse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route.ServeHTTP(w, r.WithContext(caller.UserContext(r.Context())))
	}))
	defer sse.Close()
	awaitAnswer(t, sse, &ask, allowFailure, answer)
	if finished, _ := caller.Chat(t, chat); finished.GetError().GetCode() != "MODEL_CIRCUIT_OPEN" {
		t.Fatalf("用户请求成功后仍应拦截系统请求：%v", finished)
	}
	if got := chatRequests.Load(); got != circuitFailures+2 {
		t.Fatalf("用户请求应在熔断期间完成两次尝试，累计出网 %d 次", got)
	}
}

func postConversation(t *testing.T, caller *modeltest.Caller, route http.Handler, path, body string, code int, message proto.Message) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(caller.UserContext(ctx), http.MethodPost, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != code {
		t.Fatalf("POST %s：HTTP %d %s", path, w.Code, w.Body)
	}
	var response struct{ Data json.RawMessage }
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if err := protojson.Unmarshal(response.Data, message); err != nil {
		t.Fatal(err)
	}
}

func awaitAnswer(t *testing.T, server *httptest.Server, ask *conversationsv1.AskResponse, allowFailure chan<- struct{}, answer string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+ask.GetEventsUrl(), nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("会话事件流：HTTP %d %v", response.StatusCode, response.Header)
	}
	close(allowFailure)
	scanner := bufio.NewScanner(response.Body)
	var text strings.Builder
	retried := false
	var eventType string
	for scanner.Scan() {
		field, value, _ := strings.Cut(scanner.Text(), ": ")
		if field == "event" {
			eventType = value
		}
		if field != "data" || (eventType != "retry_scheduled" && eventType != "item_delta" && eventType != "run_finished") {
			continue
		}
		var record conversationsv1.ConversationEvent
		if err := protojson.Unmarshal([]byte(value), &record); err != nil {
			t.Fatal(err)
		}
		if record.GetRunId() != ask.GetRunId() {
			continue
		}
		event := record.GetRun()
		if retry := event.GetRetryScheduled(); retry != nil {
			retried = retry.GetError().GetCode() == "MODEL_SERVER_ERROR"
		}
		text.WriteString(event.GetItemDelta().GetText())
		if finished := event.GetRunFinished(); finished != nil {
			if !retried || text.String() != answer || finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
				t.Fatalf("提问结束后应保留用户身份，绕过熔断并推送重试结果：重试=%t，正文=%q，终态=%v", retried, text.String(), finished)
			}
			return
		}
	}
	t.Fatalf("会话事件流缺少运行终态：%v", scanner.Err())
}
