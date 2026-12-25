package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/modeltest"
	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	cv "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/encoding/protojson"
)

type loopClient struct {
	t       *testing.T
	caller  *modeltest.Caller
	route   http.Handler
	id, run string
}

func startLoop(t *testing.T, dir, url string, steps int, extra ...sdk.Plugin) *loopClient {
	t.Helper()
	var conv map[string]int
	if steps > 0 {
		conv = map[string]int{"maxSteps": steps}
	}
	return startLoopWithConfig(t, dir, url, conv, extra...)
}

func startLoopWithConfig(t *testing.T, dir, url string, conv map[string]int, extra ...sdk.Plugin) *loopClient {
	t.Helper()
	caller := &modeltest.Caller{}
	plugins := []sdk.Plugin{plugintest.NewStorage(dir), plugintest.NewSecrets(), plugintest.NewEgress(), plugintest.WithHelper("tools", nil), plugintest.WithHelper("agents", nil), plugintest.WithHelper("conversations", nil), plugintest.WithHelper("llmapi", nil), plugintest.WithHelper("models", nil), plugintest.WithHelper("projects", nil), caller}
	var config map[string]yaml.Node
	if len(conv) > 0 {
		var node yaml.Node
		if err := node.Encode(conv); err != nil {
			t.Fatal(err)
		}
		config = map[string]yaml.Node{"conversations": node}
	}
	if err := plugintest.Start(t, plugintest.Options{ProfileConfig: config, CriticalPluginIDs: []string{"storage", "secrets", "egress", "tools", "agents", "conversations", "llmapi", "models", "projects", "server"}}, append(plugins, extra...)...); err != nil {
		t.Fatal(err)
	}
	c := &loopClient{t: t, caller: caller, route: caller.Route(t, "conversations")}
	if url != "" {
		ref := caller.Register(t, url)
		caller.SetCapabilities(t, ref, false, true, "{}")
		var created cv.CreateConversationResponse
		postConversation(t, caller, c.route, "/api/conversations", "{}", 201, &created)
		c.id = created.GetConversation().GetMetadata().GetId()
	}
	return c
}
func (c *loopClient) ask() {
	var a cv.AskResponse
	postConversation(c.t, c.caller, c.route, "/api/conversations/"+c.id+"/ask", `{"text":"查询"}`, 202, &a)
	c.run = a.RunId
}
func (c *loopClient) get(path string) []byte {
	ctx, cancel := context.WithTimeout(c.t.Context(), 10*time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	c.route.ServeHTTP(w, httptest.NewRequestWithContext(c.caller.UserContext(ctx), "GET", "/api/conversations/"+c.id+path, nil))
	if w.Code != 200 {
		c.t.Fatalf("读取会话 %d %s", w.Code, w.Body)
	}
	return w.Body.Bytes()
}
func (c *loopClient) wait(want commonv1.RunStatus) *cv.GetConversationResponse {
	c.t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		var body struct{ Data json.RawMessage }
		if err := json.Unmarshal(c.get(""), &body); err != nil {
			c.t.Fatal(err)
		}
		var d cv.GetConversationResponse
		if err := protojson.Unmarshal(body.Data, &d); err != nil {
			c.t.Fatal(err)
		}
		if c.id == "jobs" && want == completed && d.RunStatus == interrupted {
			c.t.Fatal("自动化重启后仍停在中断状态")
		}
		if d.RunStatus == want {
			return &d
		}
		if d.RunStatus == commonv1.RunStatus_RUN_STATUS_WAITING_APPROVAL && want == commonv1.RunStatus_RUN_STATUS_STOPPED || time.Now().After(deadline) || d.RunStatus == commonv1.RunStatus_RUN_STATUS_FAILED {
			c.t.Fatalf("期望 %v，实际 %v", want, &d)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
func (c *loopClient) control(action, body string) {
	postConversation(c.t, c.caller, c.route, "/api/conversations/control/"+c.id+"/runs/"+c.run+"/"+action, body, 202, &cv.RunControlResponse{})
}

func sendCalls(w http.ResponseWriter, calls ...string) {
	var tools []map[string]any
	for i, call := range calls {
		name, args, _ := strings.Cut(call, " ")
		tools = append(tools, map[string]any{"index": i, "id": fmt.Sprintf("call%d", i), "type": "function", "function": map[string]string{"name": name, "arguments": args}})
	}
	data, _ := json.Marshal(tools)
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":%s},"finish_reason":"tool_calls"}]}

data: [DONE]

`, data)
}
func answer(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"完成"},"finish_reason":"stop"}]}

data: [DONE]

`)
}

func TestToolLoopBudget(t *testing.T) {
	var n atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools    []json.RawMessage
			Messages []struct {
				Role    string
				Content any
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if len(body.Tools) == 0 {
			answer(w)
			return
		}
		turn := n.Add(1)
		hint, _ := body.Messages[1].Content.(string)
		if got, want := strings.Contains(hint, "连续"), turn == 5 || turn == 7 || turn == 10; got != want {
			t.Errorf("第 %d 次模型请求重复提醒有误 %s", turn, hint)
		}
		switch turn {
		case 1:
			sendCalls(w, "web_read {", `web_read {"url":true}`)
		case 26:
			answer(w)
		default:
			if turn > 10 {
				sendCalls(w, "web_poll {}")
			} else if turn%2 == 0 {
				sendCalls(w, `web_read {"a":1, "b":2}`)
			} else {
				sendCalls(w, `web_read {"b":2,"a":1}`)
			}
		}
	}))
	defer upstream.Close()
	c := startLoop(t, t.TempDir(), upstream.URL, 0, &webTools{calls: make(chan string, 32)})
	c.ask()
	d := c.wait(commonv1.RunStatus_RUN_STATUS_WAITING_CONTINUATION)
	if n.Load() != 25 || d.Steps != 25 || !d.Items[3].GetToolResult().GetIsError() || !d.Items[4].GetToolResult().GetIsError() {
		t.Fatalf("工具上限或错误结果有误 %d %v", n.Load(), d)
	}
	c.control("extend", fmt.Sprintf(`{"viewRevision":%q}`, d.ViewRevision))
	d = c.wait(commonv1.RunStatus_RUN_STATUS_COMPLETED)
	if n.Load() != 26 || d.Steps != 26 || d.MaxSteps != 50 || d.LastRunId != c.run {
		t.Fatalf("追加额度后运行异常 %v", d)
	}
}

func TestCompletedModelStepCount(t *testing.T) {
	for _, steps := range []int32{1, 2, 25} {
		t.Run(fmt.Sprint(steps), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Tools []json.RawMessage }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				if len(req.Tools) == 0 || calls.Add(1) == steps {
					answer(w)
					return
				}
				sendCalls(w, "current_time {}")
			}))
			defer server.Close()
			c := startLoop(t, t.TempDir(), server.URL, 0)
			c.ask()
			d := c.wait(completed)
			if d.Steps != steps || d.ActiveRunId != "" || strings.Contains(string(c.get("/export")), "run_paused") {
				t.Fatalf("完成时应计入最终回答，无需追加额度，预期 %d 实际 %d", steps, d.Steps)
			}
		})
	}
}
