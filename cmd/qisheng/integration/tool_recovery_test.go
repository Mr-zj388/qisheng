package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	cv "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	tv "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"github.com/Mr-zj388/qisheng/sdk/toolprovider"
	"google.golang.org/protobuf/types/known/structpb"
)

type webTools struct {
	tv.UnimplementedToolProviderServer
	calls  chan string
	block  bool
	gate   chan struct{}
	before atomic.Bool
}

func (*webTools) Manifest() *kernelv1.Manifest {
	declaration, _ := structpb.NewStruct(map[string]any{"toolNames": []any{"web_read", "web_write", "web_delete", "web_fetch"}})
	return &kernelv1.Manifest{Id: "web", Version: "0.0.0", Provides: []*kernelv1.ServiceProvision{{ServiceName: tv.ToolProvider_ServiceDesc.ServiceName, Declaration: declaration}}}
}
func (p *webTools) Start(_ context.Context, host sdk.Host) error {
	tv.RegisterToolProviderServer(host, p)
	return nil
}
func (p *webTools) Describe(ctx context.Context, _ *tv.DescribeRequest) (*tv.DescribeResponse, error) {
	// 获批续跑时阻塞在重新评估，故意停在首个派发标记之前。
	if p.before.Load() {
		p.calls <- "evaluating"
		<-ctx.Done()
		return nil, ctx.Err()
	}
	schema, _ := structpb.NewStruct(map[string]any{"type": "object", "properties": map[string]any{"url": map[string]any{"type": "string"}}})
	return &tv.DescribeResponse{Tools: []*tv.ToolDefinition{
		{Name: "web_read", InputSchema: schema, RiskLevel: tv.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY, ConcurrencySafe: true},
		{Name: "web_write", InputSchema: schema, RiskLevel: tv.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE},
		{Name: "web_delete", InputSchema: schema, RiskLevel: tv.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS},
		{Name: "web_fetch", InputSchema: schema, RiskLevel: tv.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY, DestinationParameter: "url", ConcurrencySafe: true},
	}}, nil
}
func (p *webTools) ExecuteTool(stream tv.ToolProvider_ExecuteToolServer) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	name := req.GetStart().GetName()
	p.calls <- name
	if p.block {
		<-stream.Context().Done()
		return stream.Context().Err()
	}
	if p.gate != nil && name == "web_read" {
		select {
		case <-p.gate:
		case <-stream.Context().Done():
			return stream.Context().Err()
		}
	}
	text := "成功"
	if name == "web_delete" {
		text = strings.Repeat("完整", 30000)
	}
	return stream.Send(&tv.ExecuteToolResponse{Frame: &tv.ExecuteToolResponse_Text{Text: text}})
}

const waiting = commonv1.RunStatus_RUN_STATUS_WAITING_APPROVAL
const completed = commonv1.RunStatus_RUN_STATUS_COMPLETED
const interrupted = commonv1.RunStatus_RUN_STATUS_INTERRUPTED

func (c *loopClient) approve(d *cv.GetConversationResponse, allow bool) {
	c.t.Helper()
	c.control("approvals", fmt.Sprintf(`{"viewRevision":%q,"decisions":[{"approvalId":%q,"approved":%t}]}`, d.ViewRevision, d.PendingApprovals[0].ApprovalId, allow))
}

func TestToolProcess(t *testing.T) {
	dir := os.Getenv("QISHENG_TEST_TOOL_DIR")
	if dir == "" {
		t.Skip("仅作强杀子进程")
	}
	stage := os.Getenv("QISHENG_TEST_TOOL_STAGE")
	provider := &webTools{calls: make(chan string, 8), block: true}
	c := startLoop(t, dir, os.Getenv("QISHENG_TEST_TOOL_MODEL"), 0, provider)
	if strings.HasPrefix(stage, "auto") {
		c.id = "jobs"
	}
	c.ask()
	if stage != "read" && !strings.HasPrefix(stage, "auto") {
		d := c.wait(waiting)
		if stage != "approval" {
			provider.before.Store(stage == "before")
			c.approve(d, true)
		}
	}
	if stage != "approval" {
		select {
		case event := <-provider.calls:
			if (stage == "before") != (event == "evaluating") {
				t.Fatal("强杀位置不符合预期", event)
			}
		case <-time.After(25 * time.Second):
			t.Fatal("未派发工具")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "ready"), []byte(c.id+" "+c.run), 0600); err != nil {
		t.Fatal(err)
	}
	<-t.Context().Done()
}

func TestKillAndResumeToolRun(t *testing.T) {
	for _, stage := range []string{"approval", "before", "read", "retry", "skip", "auto", "auto-read"} {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			if strings.HasPrefix(stage, "auto") {
				sessions := filepath.Join(dir, "plugins", "conversations", "files", "sessions")
				if err := os.MkdirAll(sessions, 0700); err != nil {
					t.Fatal(err)
				}
				history := `{"version":1,"id":"meta","sequence":"1","type":"metadata","metadata":{"id":"jobs","type":"CONVERSATION_TYPE_AUTOMATION"}}
{"version":1,"id":"mode","parentId":"meta","sequence":"2","type":"approval_mode_changed","approvalModeChanged":{"mode":"APPROVAL_MODE_FULL_ACCESS"}}
`
				if err := os.WriteFile(filepath.Join(sessions, "jobs.jsonl"), []byte(history), 0600); err != nil {
					t.Fatal(err)
				}
			}
			requests := make(chan string, 8)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				var body struct{ Tools []json.RawMessage }
				if err := json.Unmarshal(raw, &body); err != nil {
					t.Error(err)
					return
				}
				if len(body.Tools) == 0 {
					answer(w)
					return
				}
				requests <- string(raw)
				if len(requests) > 1 {
					answer(w)
					return
				}
				if stage == "auto-read" {
					sendCalls(w, "web_read {}")
					return
				}
				if stage == "read" {
					sendCalls(w, "web_read {}", `web_fetch {"url":"https://unknown.example/private"}`)
					return
				}
				if stage == "retry" {
					// 让会话在审批前保存一次正文检查点，随后同一条目完整落盘。
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"即将写入\"}}]}\n\n")
					if err := http.NewResponseController(w).Flush(); err != nil {
						t.Error(err)
						return
					}
					time.Sleep(2 * time.Second)
				}
				sendCalls(w, "web_write {}", "web_read {}")
			}))
			defer upstream.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestToolProcess$")
			cmd.Env = append(os.Environ(), "TMPDIR="+dir, "TMP="+dir, "TEMP="+dir, "QISHENG_TEST_TOOL_DIR="+dir, "QISHENG_TEST_TOOL_STAGE="+stage, "QISHENG_TEST_TOOL_MODEL="+upstream.URL)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			var ready []byte
			for len(ready) == 0 {
				select {
				case err := <-done:
					t.Fatalf("工具子进程提前退出 %v", err)
				case <-time.After(40 * time.Millisecond):
					ready, _ = os.ReadFile(filepath.Join(dir, "ready"))
				}
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil {
				t.Fatal("子进程没有被强制终止")
			}
			provider := &webTools{calls: make(chan string, 8)}
			c := startLoop(t, dir, "", 0, provider)
			c.id, c.run, _ = strings.Cut(string(ready), " ")
			if strings.HasPrefix(stage, "auto") {
				d := c.wait(completed)
				if len(provider.calls) != 1 || <-provider.calls != "web_read" || len(requests) != 2 || d.LastRunId != c.run {
					t.Fatal("无人值守恢复重复派发了写调用或未自动续跑", d)
				}
				<-requests
				if body := <-requests; stage == "auto" && !strings.Contains(body, "勿盲目重试") {
					t.Fatal("未告知模型上次写入结果未知")
				}
				return
			}
			want := interrupted
			if stage == "approval" {
				want = waiting
			}
			d := c.wait(want)
			if len(requests) != 1 || len(provider.calls) != 0 {
				t.Fatal("重启自动重发请求")
			}
			offset := 1
			if stage == "retry" {
				if len(d.Items) != 4 || d.Items[1].GetMessage().GetContent()[0].GetText().GetText() != "即将写入" {
					t.Fatalf("恢复时重复补写已提交的检查点 %v", d.Items)
				}
				offset = 2
			}
			first := d.Items[offset].GetToolCall().CallId
			second := d.Items[offset+1].GetToolCall().CallId
			if d.ToolActivities[second].DispatchedAt != "" {
				t.Fatal("后续调用被标成已派发")
			}
			switch stage {
			case "before":
				if len(d.UnknownCalls) != 0 || d.ToolActivities[first].DispatchedAt != "" || len(d.PendingApprovals) != 0 {
					t.Fatal("已批准但未派发的调用不能标记为结果未知", d)
				}
				c.control("resume", fmt.Sprintf(`{"viewRevision":%q}`, d.ViewRevision))
			case "approval":
				if len(d.UnknownCalls) != 0 || len(d.PendingApprovals) != 1 || d.ToolActivities[first].DispatchedAt != "" {
					t.Fatal(d)
				}
				c.approve(d, true)
			case "read":
				if len(d.UnknownCalls) != 0 || d.ToolActivities[first].DispatchedAt == "" {
					t.Fatal(d)
				}
				c.control("resume", fmt.Sprintf(`{"viewRevision":%q}`, d.ViewRevision))
				d = c.wait(waiting)
				if len(provider.calls) != 1 || <-provider.calls != "web_read" || d.PendingApprovals[0].Evaluation.CallId != second {
					t.Fatal("只读恢复绕过了未知目的地审批")
				}
				c.approve(d, false)
			default:
				if len(d.UnknownCalls) != 1 || d.UnknownCalls[0] != first {
					t.Fatal(d)
				}
				c.control("resume", fmt.Sprintf(`{"viewRevision":%q,"choices":[{"callId":%q,"action":"RECOVERY_ACTION_%s"}]}`, d.ViewRevision, first, strings.ToUpper(stage)))
				if stage == "retry" {
					d = c.wait(waiting)
					if len(provider.calls) != 0 {
						t.Fatal("重新执行沿用了上一次批准")
					}
					c.approve(d, true)
				}
			}
			d = c.wait(completed)
			if d.LastRunId != c.run || len(requests) != 2 {
				t.Fatalf("没有从原运行继续 %v", d)
			}
			<-requests
			request := <-requests
			if strings.Contains(request, "turn_aborted") {
				t.Fatal("工具调用与结果之间夹入中断提示")
			}
			switch stage {
			case "read":
				if len(provider.calls) != 0 || !strings.Contains(request, "用户拒绝") {
					t.Fatal("拒绝后未回传错误")
				}
			case "skip":
				if len(provider.calls) != 1 || <-provider.calls != "web_read" || !strings.Contains(request, "勿盲目重试") {
					t.Fatal("未知写调用未正确跳过")
				}
			default:
				if len(provider.calls) != 2 || <-provider.calls != "web_write" || <-provider.calls != "web_read" {
					t.Fatal("工具派发顺序有误")
				}
			}
		})
	}
}

func (c *loopClient) put(plugin, path, body string) {
	c.t.Helper()
	req := httptest.NewRequestWithContext(c.caller.UserContext(c.t.Context()), "PUT", path, strings.NewReader(body))
	w := httptest.NewRecorder()
	c.caller.Route(c.t, plugin).ServeHTTP(w, req)
	if w.Code != 200 {
		c.t.Fatalf("PUT %s: %d %s", path, w.Code, w.Body)
	}
}

func TestMixedBatchApprovalAndSpill(t *testing.T) {
	p := &webTools{calls: make(chan string, 16), gate: make(chan struct{})}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"tools"`) || strings.Contains(string(raw), `"role":"tool"`) {
			answer(w)
			return
		}
		sendCalls(w, "web_read {}", "web_read {}", "web_write {}", "web_delete {}", "web_read {}")
	}))
	defer upstream.Close()
	c := startLoop(t, t.TempDir(), upstream.URL, 0, p)
	c.put("tools", "/api/tools/settings", `{"mode":"APPROVAL_MODE_FULL_ACCESS"}`)
	d := c.wait(0)
	if d.ApprovalMode != commonv1.ApprovalMode_APPROVAL_MODE_FULL_ACCESS {
		t.Fatal(d)
	}
	c.put("agents", "/api/agents/control/default/approval-mode", `{"mode":"APPROVAL_MODE_ASSISTED"}`)
	if c.wait(0).ApprovalMode != commonv1.ApprovalMode_APPROVAL_MODE_ASSISTED {
		t.Fatal("模板未覆盖全局")
	}
	modePath := "/api/conversations/control/" + c.id + "/approval-mode"
	c.put("conversations", modePath, fmt.Sprintf(`{"mode":"APPROVAL_MODE_REQUEST","viewRevision":%q}`, d.ViewRevision))
	c.ask()
	for range 2 {
		select {
		case name := <-p.calls:
			if name != "web_read" {
				t.Fatal(name)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("读调用未并行")
		}
	}
	log := string(c.get("/export"))
	if strings.Count(log, `"type":"tool_dispatched"`) != 2 || strings.LastIndex(log, `"toolCall":`) > strings.Index(log, `"type":"tool_dispatched"`) {
		t.Fatal("派发前未逐个提交意图及标记", log)
	}
	close(p.gate)
	d = c.wait(waiting)
	if d.RunApprovalMode != commonv1.ApprovalMode_APPROVAL_MODE_REQUEST || len(d.PendingApprovals) != 2 || len(p.calls) != 0 {
		t.Fatal("待审批项未阻止后续执行", d)
	}
	if !strings.Contains(string(c.get("/export")), "approvalFingerprint") || strings.Contains(string(c.get("")), "approvalFingerprint") {
		t.Fatal("仅原始导出应含审批指纹")
	}
	c.checkApprovalStream()
	c.put("conversations", modePath, fmt.Sprintf(`{"mode":"APPROVAL_MODE_FULL_ACCESS","viewRevision":%q}`, d.ViewRevision))
	c.control("approvals", fmt.Sprintf(`{"viewRevision":%q,"decisions":[{"approvalId":%q,"approved":true,"scope":"APPROVAL_RULE_SCOPE_TOOL"}]}`, d.ViewRevision, d.PendingApprovals[0].ApprovalId))
	d = c.wait(waiting)
	if len(d.PendingApprovals) != 1 || len(p.calls) != 0 {
		t.Fatal("部分决定提前续跑", d)
	}
	c.approve(d, true)
	d = c.wait(completed)
	if len(p.calls) != 3 || <-p.calls != "web_write" || <-p.calls != "web_delete" || <-p.calls != "web_read" {
		t.Fatal("未按模型顺序执行")
	}
	id := d.Items[4].GetToolCall().CallId
	if d.ToolActivities[id].Spill == nil || string(c.get("/runs/"+c.run+"/tools/"+id+"/spill")) != strings.Repeat("完整", 30000) {
		t.Fatal("未按原调用取回全文")
	}
	log = string(c.get("/export"))
	if strings.Count(log, `"type":"run_paused"`) != 1 || strings.Count(log, `"type":"approval_decided"`) != 2 {
		t.Fatal("审批事件未按批次挂起和逐个记录")
	}
}

func TestAutomationToolLimitAndKnownURLs(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "plugins", "conversations", "files", "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	const history = `{"version":1,"id":"meta","sequence":"1","type":"metadata","metadata":{"id":"jobs","type":"CONVERSATION_TYPE_AUTOMATION"}}
{"version":1,"id":"q","parentId":"meta","sequence":"2","type":"question","runId":"old","question":{"item":{"id":"q1","status":"ITEM_STATUS_COMPLETED","message":{"role":"MESSAGE_ROLE_USER","content":[{"text":{"text":"https://known.example/page#section"}}]}}}}
{"version":1,"id":"e","parentId":"q","sequence":"3","type":"item_completed","runId":"old","run":{"itemCompleted":{"id":"e1","status":"ITEM_STATUS_COMPLETED","toolResult":{"callId":"error","isError":true,"content":[{"text":{"text":"https://bad.example/"}}]}}}}
{"version":1,"id":"r","parentId":"e","sequence":"4","type":"item_completed","runId":"old","run":{"itemCompleted":{"id":"r1","status":"ITEM_STATUS_COMPLETED","toolResult":{"callId":"read","content":[{"text":{"text":"https://result.example/"}}]}}}}
{"version":1,"id":"s","parentId":"r","sequence":"5","type":"context_compacted","runId":"old","run":{"contextCompacted":{"summary":"https://invented.example/"}}}
{"version":1,"id":"end","parentId":"s","sequence":"6","type":"run_finished","runId":"old","run":{"runFinished":{"status":"RUN_STATUS_COMPLETED"}}}
`
	if err := os.WriteFile(filepath.Join(sessions, "jobs.jsonl"), []byte(history), 0600); err != nil {
		t.Fatal(err)
	}
	p := &webTools{calls: make(chan string, 8)}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sendCalls(w, `web_fetch {"url":"https://known.example/page"}`, `web_fetch {"url":"https://result.example/"}`, `web_fetch {"url":"https://invented.example/"}`, `web_fetch {"url":"https://bad.example/"}`, "web_write {}")
	}))
	defer upstream.Close()
	c := startLoop(t, dir, upstream.URL, 1, p)
	c.id = "jobs"
	c.ask()
	d := c.wait(commonv1.RunStatus_RUN_STATUS_STOPPED)
	if len(p.calls) != 2 || d.LastRun.GetError().GetCode() != "RUN_STEP_LIMIT" {
		t.Fatalf("无人值守审批或步数限制错误 %v", d)
	}
}

func (c *loopClient) checkApprovalStream() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.route.ServeHTTP(w, r.WithContext(c.caller.UserContext(r.Context())))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(c.t.Context(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "GET", server.URL+"/api/conversations/"+c.id+"/events?after=0", nil)
	if err != nil {
		c.t.Fatal(err)
	}
	resp, err := server.Client().Do(request)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	scanner := bufio.NewScanner(resp.Body)
	approvals := 0
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "approvalFingerprint") {
			c.t.Fatal("浏览器接收到审批指纹")
		}
		if line == "event: approval_requested" {
			approvals++
		}
		if line == "event: run_paused" && approvals == 2 {
			return
		}
	}
	c.t.Fatalf("未按调用推送审批并挂起 %d %v", approvals, scanner.Err())
}

func TestStopDispatchedWrite(t *testing.T) {
	provider := &webTools{calls: make(chan string, 8), block: true}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sendCalls(w, "web_delete {}", "web_read {}") }))
	defer upstream.Close()
	c := startLoop(t, t.TempDir(), upstream.URL, 0, provider)
	c.ask()
	c.approve(c.wait(waiting), true)
	select {
	case <-provider.calls:
	case <-time.After(10 * time.Second):
		t.Fatal("危险工具未派发")
	}
	c.stop()
	d := c.wait(commonv1.RunStatus_RUN_STATUS_STOPPED)
	if len(d.UnknownCalls) != 1 || d.UnknownCalls[0] != d.Items[1].GetToolCall().CallId || len(provider.calls) > 0 {
		t.Fatal("停止后未能按调用辨别结果未知", d)
	}
	w := httptest.NewRecorder()
	c.route.ServeHTTP(w, httptest.NewRequestWithContext(c.caller.UserContext(t.Context()), "POST", "/api/conversations/"+c.id+"/compact", strings.NewReader("{}")))
	if w.Code != 409 || !strings.Contains(w.Body.String(), "TOOL_RECOVERY_REQUIRED") {
		t.Fatalf("手动压缩未保留结果未知决策 %d %s", w.Code, w.Body)
	}
	if got := c.wait(commonv1.RunStatus_RUN_STATUS_STOPPED); len(got.UnknownCalls) != 1 || got.UnknownCalls[0] != d.UnknownCalls[0] {
		t.Fatalf("结果未知调用丢失 %v", got)
	}
	w = httptest.NewRecorder()
	c.route.ServeHTTP(w, httptest.NewRequestWithContext(c.caller.UserContext(t.Context()), "POST", "/api/conversations/"+c.id+"/continue", nil))
	if w.Code != http.StatusConflict {
		t.Fatalf("旧继续入口绕过了结果未知决策 %d", w.Code)
	}
}

func TestBrokenToolBranchDoesNotBlockStartup(t *testing.T) {
	dir := t.TempDir()
	sessions := filepath.Join(dir, "plugins", "conversations", "files", "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	const history = `{"version":1,"id":"meta","sequence":"1","type":"metadata","metadata":{"id":"broken","type":"CONVERSATION_TYPE_GENERAL"}}
{"version":1,"id":"q","sequence":"2","type":"question"
{"version":1,"id":"start","parentId":"q","sequence":"3","type":"run_started","runId":"bad","run":{"runId":"bad","runStarted":{"maxSteps":25}}}
`
	path := filepath.Join(sessions, "broken.jsonl")
	if err := os.WriteFile(path, []byte(history), 0600); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w) }))
	defer upstream.Close()
	c := startLoop(t, dir, upstream.URL, 0)
	c.ask()
	c.wait(completed)
	for _, endpoint := range []string{"broken/ask", "control/broken/runs/bad/resume"} {
		w := httptest.NewRecorder()
		body := "{}"
		if strings.HasSuffix(endpoint, "/ask") {
			body = `{"text":"不可继续"}`
		}
		c.route.ServeHTTP(w, httptest.NewRequestWithContext(c.caller.UserContext(t.Context()), "POST", "/api/conversations/"+endpoint, strings.NewReader(body)))
		if w.Code != 503 && w.Code != 409 {
			t.Fatalf("坏分支仍可推进 %d %s", w.Code, w.Body)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != history {
		t.Fatalf("坏分支日志被改写 %v", err)
	}
}

type changingTools struct {
	*webTools
	descriptions atomic.Int32
}

func (p *changingTools) Describe(ctx context.Context, req *tv.DescribeRequest) (*tv.DescribeResponse, error) {
	catalog, err := p.webTools.Describe(ctx, req)
	if p.descriptions.Add(1) >= 3 {
		catalog.Tools[0].RiskLevel = tv.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE
		catalog.Tools[0].ConcurrencySafe = false
	}
	return catalog, err
}
func (p *changingTools) Start(_ context.Context, h sdk.Host) error {
	tv.RegisterToolProviderServer(h, p)
	return nil
}

func (c *loopClient) stop() {
	c.t.Helper()
	path := "/api/conversations/" + c.id + "/runs/" + c.run + "/stop"
	w := httptest.NewRecorder()
	c.route.ServeHTTP(w, httptest.NewRequestWithContext(c.caller.UserContext(c.t.Context()), "POST", path, nil))
	if w.Code != 200 {
		c.t.Fatal(w.Body)
	}
}

func TestRiskChangeBeforeDispatch(t *testing.T) {
	for _, mode := range []string{"ASSISTED", "FULL_ACCESS"} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/restart=%t", mode, restart), func(t *testing.T) {
				dir := t.TempDir()
				p := &changingTools{webTools: &webTools{calls: make(chan string, 5), block: true}}
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { sendCalls(w, "web_read {}") }))
				defer upstream.Close()
				var id, run, approval, call string
				pause := func(t *testing.T) *loopClient {
					c := startLoop(t, dir, upstream.URL, 0, p)
					c.put("tools", "/api/tools/settings", fmt.Sprintf(`{"mode":"APPROVAL_MODE_%s"}`, mode))
					c.ask()
					d := c.wait(waiting)
					if len(p.calls) != 0 || len(d.PendingApprovals) != 1 || d.PendingApprovals[0].Evaluation.RiskLevel != tv.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE || len(d.UnknownCalls) != 0 {
						t.Fatalf("风险变化时未重新审批 %v", d)
					}
					id, run, approval, call = c.id, c.run, d.PendingApprovals[0].ApprovalId, d.PendingApprovals[0].Evaluation.CallId
					c.stop()
					return c
				}
				var c *loopClient
				if restart {
					if !t.Run("停止", func(t *testing.T) { pause(t) }) {
						return
					}
					c = startLoop(t, dir, "", 0, p)
					c.id, c.run = id, run
				} else {
					c = pause(t)
				}
				stopped := commonv1.RunStatus_RUN_STATUS_STOPPED
				d := c.wait(stopped)
				c.control("resume", fmt.Sprintf(`{"viewRevision":%q}`, d.ViewRevision))
				deadline := time.Now().Add(15 * time.Second)
				for !strings.Contains(string(c.get("")), "RUN_STATUS_WAITING_APPROVAL") {
					select {
					case <-p.calls:
						c.stop()
						state := c.wait(stopped)
						t.Fatalf("恢复绕过重新审批，未决 %d，结果未知 %d，决定 %d", len(state.PendingApprovals), len(state.UnknownCalls), strings.Count(string(c.get("/export")), `"type":"approval_decided"`))
					case <-time.After(20 * time.Millisecond):
						if time.Now().After(deadline) {
							t.Fatal("恢复后未回到等待审批")
						}
					}
				}
				d = c.wait(waiting)
				log := string(c.get("/export"))
				if len(p.calls) != 0 || len(d.PendingApprovals) != 1 || d.PendingApprovals[0].ApprovalId != approval || d.PendingApprovals[0].Evaluation.CallId != call || len(d.UnknownCalls) != 0 || strings.Count(log, `"type":"approval_requested"`) != 1 || strings.Contains(log, `"type":"approval_decided"`) {
					t.Fatalf("未保留原审批 %v", d)
				}
				c.approve(d, true)
				select {
				case <-p.calls:
				case <-time.After(10 * time.Second):
					t.Fatal("重新审批后未执行")
				}
				c.stop()
				d = c.wait(stopped)
				if len(d.PendingApprovals) != 0 || len(d.UnknownCalls) != 1 || d.UnknownCalls[0] != call || len(p.calls) != 0 {
					t.Fatalf("未按审批后的写入风险恢复 %v", d)
				}
			})
		}
	}
}

type photoTools struct {
	*webTools
	storage   storagev1.StorageServiceClient
	hash      string
	interrupt chan *cancelImageSend
}

func (p *photoTools) Manifest() *kernelv1.Manifest {
	m := p.webTools.Manifest()
	m.Dependencies = []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}}
	return m
}
func (p *photoTools) Start(ctx context.Context, h sdk.Host) error {
	conn, err := h.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.storage = storagev1.NewStorageServiceClient(conn)
	paths, err := p.storage.GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return err
	}
	files, err := filestore.Open(paths.FilesDir)
	if err != nil {
		return err
	}
	h.Defer(files.Close)
	p.hash, err = files.Put(strings.NewReader("测试图片内容"))
	if err != nil {
		return err
	}
	tv.RegisterToolProviderServer(h, p)
	return nil
}
func (p *photoTools) ExecuteTool(stream tv.ToolProvider_ExecuteToolServer) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	if p.interrupt != nil {
		probe := <-p.interrupt
		probe.ToolProvider_ExecuteToolServer = stream
		stream = probe
		defer close(probe.finished)
	}
	return toolprovider.SendImage(stream, req.GetStart(), storage.NewClient(p.storage, nil), toolprovider.Image{Hash: p.hash, AttachmentID: "photo", MediaType: "image/png"})
}
func TestToolImageReturnsFullQuota(t *testing.T) {
	p := &photoTools{webTools: &webTools{}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), `"tools"`) && !strings.Contains(string(data), `"role":"tool"`) {
			sendCalls(w, "web_read {}")
			return
		}
		answer(w)
	}))
	defer upstream.Close()
	c := startLoop(t, t.TempDir(), upstream.URL, 0, p)
	c.ask()
	d := c.wait(completed)
	if result := d.Items[2].GetToolResult(); result.GetIsError() || len(result.GetContent()) != 1 || !strings.Contains(result.Content[0].GetText().GetText(), "图片") {
		t.Fatal("未收到图片占位", result)
	}
	p.assertQuota(t)
}

func (p *photoTools) assertQuota(t *testing.T) {
	t.Helper()
	for i := range 1024 {
		if _, err := p.storage.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: p.hash, ReaderPluginId: "tools"}); err != nil {
			t.Fatalf("工具图片额度仅恢复 %d/1024: %v", i, err)
		}
	}
}

type redirectFetch struct{ *webTools }

func (p *redirectFetch) Start(_ context.Context, h sdk.Host) error {
	tv.RegisterToolProviderServer(h, p)
	return nil
}
func (p *redirectFetch) ExecuteTool(stream tv.ToolProvider_ExecuteToolServer) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	if err := stream.Send(&tv.ExecuteToolResponse{Frame: &tv.ExecuteToolResponse_Destination{Destination: "https://other.example/next"}}); err != nil {
		return err
	}
	_, err := stream.Recv()
	return err
}

func TestRedirectReapprovalIsNotUnknown(t *testing.T) {
	dir := t.TempDir()
	var id, run, approval, beforePause string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sendCalls(w, `web_fetch {"url":"https://source.example/"}`)
	}))
	defer server.Close()
	if !t.Run("再审批时停止", func(t *testing.T) {
		c := startLoop(t, dir, server.URL, 0, &redirectFetch{&webTools{}})
		c.ask()
		id, run = c.id, c.run
		d := c.wait(waiting)
		first := d.PendingApprovals[0]
		c.approve(d, true)
		d = c.wait(waiting)
		next := d.PendingApprovals[0]
		approval = next.ApprovalId
		if next.ApprovalId == first.ApprovalId || next.Evaluation.CallId != first.Evaluation.CallId || next.Evaluation.DestinationOrigin != "https://other.example" || d.ToolActivities[next.Evaluation.CallId].DispatchedAt == "" {
			t.Fatal("未触发同一调用的重定向再审批", d)
		}
		// 同一份真实日志同时覆盖“审批请求已刷盘，尚未写入挂起事件”与挂起后停止。
		log := string(c.get("/export"))
		pos := strings.LastIndex(log, `"type":"run_paused"`)
		if pos < 0 {
			t.Fatal("缺少挂起事件")
		}
		beforePause = log[:strings.LastIndex(log[:pos], "\n")+1]
		c.stop()
		d = c.wait(commonv1.RunStatus_RUN_STATUS_STOPPED)
		if len(d.UnknownCalls) != 0 || len(d.PendingApprovals) != 1 {
			t.Fatal("再审批调用被误判为结果未知", d.UnknownCalls)
		}
	}) {
		return
	}
	t.Run("再审批请求刷盘后立即中断", func(t *testing.T) {
		crashed := t.TempDir()
		sessions := filepath.Join(crashed, "plugins", "conversations", "files", "sessions")
		if err := os.MkdirAll(sessions, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sessions, id+".jsonl"), []byte(beforePause), 0600); err != nil {
			t.Fatal(err)
		}
		restarted := startLoop(t, crashed, "", 0, &redirectFetch{&webTools{}})
		restarted.id, restarted.run = id, run
		state := restarted.wait(interrupted)
		if len(state.UnknownCalls) != 0 || len(state.PendingApprovals) != 1 || state.PendingApprovals[0].ApprovalId != approval || strings.Contains(string(restarted.get("/export")), `"type":"tool_result_unknown"`) {
			t.Fatal("中断恢复时将再审批误判为结果未知", state.UnknownCalls)
		}
	})
	c := startLoop(t, dir, "", 0, &redirectFetch{&webTools{}})
	c.id, c.run = id, run
	d := c.wait(commonv1.RunStatus_RUN_STATUS_STOPPED)
	if len(d.UnknownCalls) != 0 || len(d.PendingApprovals) != 1 || d.PendingApprovals[0].ApprovalId != approval {
		t.Fatal("重启后丢失再审批状态", d)
	}
	c.control("resume", fmt.Sprintf(`{"viewRevision":%q}`, d.ViewRevision))
	d = c.wait(waiting)
	if len(d.UnknownCalls) != 0 || len(d.PendingApprovals) != 1 || d.PendingApprovals[0].ApprovalId != approval || strings.Count(string(c.get("/export")), `"type":"tool_dispatched"`) != 1 {
		t.Fatal("恢复重定向审批时重复派发或更换了审批", d)
	}
}

func TestDispatchedDangerousToolTimeoutMarksUnknown(t *testing.T) {
	var turns atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"tools"`) {
			answer(w)
			return
		}
		if turns.Add(1) == 1 {
			sendCalls(w, "web_delete {}")
			return
		}
		answer(w)
	}))
	defer upstream.Close()
	provider := &webTools{calls: make(chan string, 4), block: true}
	c := startLoopWithConfig(t, t.TempDir(), upstream.URL, map[string]int{"runTimeoutMs": 2000}, provider)
	c.ask()
	d := c.wait(waiting)
	c.approve(d, true)
	select {
	case got := <-provider.calls:
		if got != "web_delete" {
			t.Fatalf("意外派发工具 %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("未派发危险工具")
	}
	d = c.wait(interrupted)
	if d.GetLastRun().GetError().GetCode() != "CONVERSATION_RUN_TIMEOUT" {
		t.Fatalf("超时错误码不对: %v", d.GetLastRun())
	}
	if len(d.UnknownCalls) != 1 {
		t.Fatalf("已派发危险调用超时后应标记为结果未知: %v", d.UnknownCalls)
	}
	c.control("resume", fmt.Sprintf(`{"viewRevision":%q,"choices":[{"callId":%q,"action":"RECOVERY_ACTION_SKIP"}]}`, d.ViewRevision, d.UnknownCalls[0]))
	c.wait(completed)
}

func TestStoppedDispatchedReadOnlyFetchReapprovesOnResume(t *testing.T) {
	var turns atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"tools"`) {
			answer(w)
			return
		}
		if turns.Add(1) == 1 {
			sendCalls(w, `web_fetch {"url":"https://unknown.example/secret"}`)
			return
		}
		answer(w)
	}))
	defer upstream.Close()
	provider := &webTools{calls: make(chan string, 4), block: true}
	c := startLoop(t, t.TempDir(), upstream.URL, 0, provider)
	c.ask()
	d := c.wait(waiting)
	firstApproval := d.PendingApprovals[0].ApprovalId
	c.approve(d, true)
	select {
	case got := <-provider.calls:
		if got != "web_fetch" {
			t.Fatalf("意外派发工具 %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("未派发只读抓取工具")
	}
	c.stop()
	d = c.wait(commonv1.RunStatus_RUN_STATUS_STOPPED)
	if len(d.UnknownCalls) != 0 {
		t.Fatalf("只读抓取停止后不应标为结果未知: %v", d.UnknownCalls)
	}
	provider.block = false
	c.control("resume", fmt.Sprintf(`{"viewRevision":%q}`, d.ViewRevision))
	d = c.wait(waiting)
	if len(d.PendingApprovals) != 1 || d.PendingApprovals[0].ApprovalId == firstApproval {
		t.Fatalf("恢复已派发的未知目的地只读抓取时必须重新请求审批: %v", d.PendingApprovals)
	}
	select {
	case got := <-provider.calls:
		t.Fatalf("未经重新审批不应直接重派工具 %s", got)
	default:
	}
	c.approve(d, true)
	c.wait(completed)
}

func TestResumeKeepsSnapshotApprovalMode(t *testing.T) {
	var turns atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(raw), `"tools"`) {
			answer(w)
			return
		}
		if turns.Add(1) == 1 {
			sendCalls(w, "web_write {}")
			return
		}
		answer(w)
	}))
	defer upstream.Close()
	provider := &webTools{calls: make(chan string, 4), block: true}
	c := startLoop(t, t.TempDir(), upstream.URL, 0, provider)
	c.ask()
	d := c.wait(waiting)
	c.approve(d, true)
	select {
	case got := <-provider.calls:
		if got != "web_write" {
			t.Fatalf("意外派发工具 %s", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("未派发写工具")
	}
	c.stop()
	d = c.wait(commonv1.RunStatus_RUN_STATUS_STOPPED)
	if len(d.UnknownCalls) != 1 {
		t.Fatalf("停止已派发写调用后应存在结果未知项: %v", d.UnknownCalls)
	}
	// 运行中断后把会话审批模式切为完全访问，恢复原运行仍须沿用原快照审批模式。
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(c.caller.UserContext(ctx), http.MethodPut, "/api/conversations/control/"+c.id+"/approval-mode",
		strings.NewReader(fmt.Sprintf(`{"viewRevision":%q,"mode":"APPROVAL_MODE_FULL_ACCESS"}`, d.ViewRevision)))
	w := httptest.NewRecorder()
	c.route.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("切换审批模式失败 %d %s", w.Code, w.Body)
	}
	provider.block = false
	c.control("resume", fmt.Sprintf(`{"viewRevision":%q,"choices":[{"callId":%q,"action":"RECOVERY_ACTION_RETRY"}]}`, d.ViewRevision, d.UnknownCalls[0]))
	d = c.wait(waiting)
	if d.ApprovalMode != commonv1.ApprovalMode_APPROVAL_MODE_FULL_ACCESS {
		t.Fatalf("会话当前审批模式应已切换为完全访问，实际 %v", d.ApprovalMode)
	}
	if d.RunApprovalMode != commonv1.ApprovalMode_APPROVAL_MODE_REQUEST {
		t.Fatalf("恢复运行应沿用原快照审批模式，实际 %v", d.RunApprovalMode)
	}
	select {
	case got := <-provider.calls:
		t.Fatalf("恢复运行不应采用切换后的完全访问模式直接派发 %s", got)
	default:
	}
	c.approve(d, true)
	c.wait(completed)
}
