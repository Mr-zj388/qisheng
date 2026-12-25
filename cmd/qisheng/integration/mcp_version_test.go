package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	mcpplugin "github.com/Mr-zj388/qisheng/plugins/mcp"
	"github.com/Mr-zj388/qisheng/sdk"
	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/proto"
)

// 两种模式都通过回环连接暂停已获准的执行。Describe、远端通知和目录刷新仍正常工作。
type pausedMCP struct {
	toolsv1.ToolProviderServer
	addr string
}

func newPausedMCP(raw json.RawMessage) (sdk.Plugin, error) {
	var addr string
	if err := json.Unmarshal(raw, &addr); err != nil {
		return nil, err
	}
	return &interceptedPlugin{Plugin: mcpplugin.New("0.0.0"), wrap: func(impl any) any {
		if provider, ok := impl.(toolsv1.ToolProviderServer); ok {
			return pausedMCP{provider, addr}
		}
		return impl
	}}, nil
}

func (p pausedMCP) ExecuteTool(stream toolsv1.ToolProvider_ExecuteToolServer) error {
	conn, err := net.DialTimeout("tcp", p.addr, 5*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
		return err
	}
	return p.ToolProviderServer.ExecuteTool(stream)
}

func TestMCPRejectsStaleExecution(t *testing.T) {
	for _, change := range []string{"定义更新", "同址重连", "切换地址", "更换令牌", "同会话刷新"} {
		t.Run(change, func(t *testing.T) { checkExecutionVersion(t, change) })
	}
}

func checkExecutionVersion(t *testing.T, change string) {
	gate, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	var callsA, callsB atomic.Int32
	serve := func(calls *atomic.Int32) (string, func(string, string, int)) {
		remote := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
		publish := func(name, description string, minLength int) {
			remote.AddTool(&mcp.Tool{Name: name, Description: description, InputSchema: map[string]any{
				"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string", "minLength": minLength}},
			}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				calls.Add(1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
			})
		}
		publish("change", "旧定义", 1)
		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
		t.Cleanup(ts.Close)
		return ts.URL, publish
	}
	addrA, publish := serve(&callsA)
	addrB, _ := serve(&callsB)
	c := startMCPWith(t, plugintest.NewStorage(t.TempDir()), plugintest.NewSecrets(), plugintest.WithHelper("mcp-paused", gate.Addr().String()))
	var saved mcpv1.Server
	const config = `{"config":{"name":"gate","url":%q}}`
	c.request(t, "POST", "", fmt.Sprintf(config, addrA), 201, &saved)
	ready := func(s *mcpv1.Server) bool { return len(s.Tools) == 1 }
	c.waitServer(t, saved.Id, ready)
	ctx, cancel := context.WithTimeout(c.user(t.Context()), 20*time.Second)
	defer cancel()
	call := &toolsv1.ToolCall{CallId: "window", Name: "mcp__gate__change", RawArguments: `{"name":"example"}`}
	version := func() string {
		list, err := c.ListTools(ctx, &toolsv1.ListToolsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range list.Tools {
			if d.Name == call.Name && d.McpServerId == saved.Id && d.McpDefinitionVersion != "" {
				return d.McpDefinitionVersion
			}
		}
		t.Fatal("找不到当前服务的工具版本")
		return ""
	}
	before := version()
	evaluate := func() *toolsv1.ToolEvaluation {
		batch, err := c.EvaluateTools(ctx, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{call}})
		if err != nil || len(batch.GetEvaluations()) != 1 {
			t.Fatal(batch, err)
		}
		return batch.Evaluations[0]
	}
	original := evaluate().ApprovalFingerprint
	if original == "" {
		t.Fatal("没有收到初始审批请求")
	}
	call.ApprovedFingerprints = []string{original}
	var res *toolsv1.CallToolResponse
	var callErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		res, callErr = c.CallTool(ctx, &toolsv1.CallToolRequest{Call: call})
	}()
	if err := gate.SetDeadline(time.Now().Add(6 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := gate.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// 进入 ExecuteTool 表明 CallTool 已按旧定义完成复核。等变更完成再放行原请求。
	switch change {
	case "定义更新":
		publish("change", "新定义", 2)
		for {
			e := evaluate()
			if e.Decision == toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL && e.ApprovalFingerprint != "" && e.ApprovalFingerprint != original {
				break
			}
			select {
			case <-done:
				t.Fatalf("未等到定义更新，调用已返回 %v，%v", res, callErr)
			case <-time.After(30 * time.Millisecond):
			}
		}
	case "同址重连":
		c.request(t, "POST", "/"+saved.Id+"/reconnect", "", 200, nil)
		c.waitServer(t, saved.Id, ready)
	case "切换地址":
		c.request(t, "PUT", "/"+saved.Id, fmt.Sprintf(config, addrB), 200, nil)
		c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return ready(s) && s.Config.Url == addrB })
	case "更换令牌":
		c.request(t, "PUT", "/"+saved.Id, fmt.Sprintf(`{"config":{"name":"gate","url":%q},"credentials":{"token":"rotated-secret"}}`, addrA), 200, nil)
		c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return ready(s) && s.HasCredentials })
	case "同会话刷新":
		// 用另一项的出现确认通知已同步，避免在防抖期内读取旧目录。
		publish("marker", "同步标记", 1)
		c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 2 })
	}
	after := version()
	unchanged := change == "同会话刷新" || change == "同址重连"
	if unchanged && after != before {
		t.Fatal("未修改配置且定义未变时不应改变版本")
	}
	if _, err = conn.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	e := res.GetEvaluation()
	if unchanged {
		if callErr != nil || e.GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW || res.GetResult() == nil || res.Result.IsError || callsA.Load() != 1 || callsB.Load() != 0 {
			t.Fatalf("配置与定义未变时应只执行一次，A=%d，B=%d，%v，%v", callsA.Load(), callsB.Load(), res, callErr)
		}
		return
	}
	if callErr != nil || e.GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY || e.GetErrorCode() != "TOOL_DEFINITION_CHANGED" || !res.GetResult().GetIsError() || callsA.Load() != 0 || callsB.Load() != 0 || before == after {
		t.Fatalf("执行前版本失效应拒绝派发，实际 A=%d，B=%d，%v，%v", callsA.Load(), callsB.Load(), res, callErr)
	}
	if current := evaluate(); current.Decision != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL || current.ApprovalFingerprint == "" || current.ApprovalFingerprint == original {
		t.Fatalf("旧批准不得用于新版本，%v", current)
	}
}

func TestMCPApprovalTracksAnnotations(t *testing.T) {
	checkMCPReapproval(t, &mcp.ToolAnnotations{OpenWorldHint: proto.Bool(true)}, toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS)
}

func TestMCPApprovalAfterRiskDowngrade(t *testing.T) {
	checkMCPReapproval(t, &mcp.ToolAnnotations{OpenWorldHint: proto.Bool(false), ReadOnlyHint: true}, toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY)
}

func checkMCPReapproval(t *testing.T, after *mcp.ToolAnnotations, risk toolsv1.ToolRiskLevel) {
	t.Helper()
	remote := mcp.NewServer(&mcp.Implementation{Name: "version", Version: "1"}, nil)
	var dispatched atomic.Int32
	publish := func(name string, a *mcp.ToolAnnotations) {
		remote.AddTool(&mcp.Tool{Name: name, Annotations: a, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			dispatched.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
		})
	}
	publish("work", &mcp.ToolAnnotations{OpenWorldHint: proto.Bool(false)})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"version","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	ctx := c.user(t.Context())
	call := &toolsv1.ToolCall{CallId: "request", Name: "mcp__version__work", RawArguments: "{}"}
	eval, err := c.EvaluateTools(ctx, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{call}})
	if err != nil || len(eval.GetEvaluations()) != 1 || eval.Evaluations[0].RiskLevel != toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS || eval.Evaluations[0].ApprovalFingerprint == "" {
		t.Fatal(eval, err)
	}
	original := eval.Evaluations[0].ApprovalFingerprint
	call.ApprovedFingerprints = []string{original}
	publish("work", after)
	// 预览不展示完整 annotations。额外发布另一个工具，确认此次目录更新已经生效。
	publish("marker", nil)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool {
		for _, tool := range s.Tools {
			if tool.Name == "work" && tool.RiskLevel == risk && len(s.Tools) == 2 {
				return true
			}
		}
		return false
	})
	result, err := c.CallTool(ctx, &toolsv1.CallToolRequest{Call: call})
	e := result.GetEvaluation()
	if err != nil || e.GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL || e.GetApprovalFingerprint() == "" || e.GetApprovalFingerprint() == original || result.GetResult() != nil || dispatched.Load() != 0 {
		t.Fatalf("旧批准应失效，派发 %d 次，%v，%v", dispatched.Load(), result, err)
	}
	if risk == toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY {
		fresh := &toolsv1.ToolCall{CallId: "new", Name: call.Name, RawArguments: "{}"}
		batch, err := c.EvaluateTools(ctx, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{fresh}})
		if err != nil || len(batch.GetEvaluations()) != 1 || batch.Evaluations[0].Decision != toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW {
			t.Fatalf("新的只读调用应正常免审，%v，%v", batch, err)
		}
	}
	call.ApprovedFingerprints = append(call.ApprovedFingerprints, e.ApprovalFingerprint)
	// 仅其他工具变化时，重新同步不能让当前工具的有效批准失效。
	remote.RemoveTools("marker")
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	result, err = c.CallTool(ctx, &toolsv1.CallToolRequest{Call: call})
	if err != nil || result.GetResult() == nil || result.GetResult().GetIsError() || dispatched.Load() != 1 {
		t.Fatalf("新批准应允许执行一次，%v，%v", result, err)
	}
}

func TestMCPApprovalSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	remote := mcp.NewServer(&mcp.Implementation{Name: "restart", Version: "1"}, nil)
	var dispatched atomic.Int32
	remote.AddTool(&mcp.Tool{Name: "work", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		dispatched.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
	t.Cleanup(ts.Close)
	var serverID, fingerprint string
	t.Run("首次启动并获得批准指纹", func(t *testing.T) {
		c := startMCP(t, dir)
		var saved mcpv1.Server
		c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"restart","url":%q}}`, ts.URL), 201, &saved)
		c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
		serverID = saved.Id
		eval, err := c.EvaluateTools(c.user(t.Context()), &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{{CallId: "pending", Name: "mcp__restart__work", RawArguments: "{}"}}})
		if err != nil || len(eval.GetEvaluations()) != 1 || eval.Evaluations[0].ApprovalFingerprint == "" {
			t.Fatal(eval, err)
		}
		fingerprint = eval.Evaluations[0].ApprovalFingerprint
	})
	t.Run("重启后旧批准仍有效", func(t *testing.T) {
		if serverID == "" || fingerprint == "" {
			t.Fatal("准备初始批准失败")
		}
		c := startMCP(t, dir)
		c.waitServer(t, serverID, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
		call := &toolsv1.ToolCall{CallId: "pending", Name: "mcp__restart__work", RawArguments: "{}", ApprovedFingerprints: []string{fingerprint}}
		res, err := c.CallTool(c.user(t.Context()), &toolsv1.CallToolRequest{Call: call})
		if err != nil || res.GetEvaluation().GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW || res.GetResult() == nil || res.Result.IsError || dispatched.Load() != 1 {
			t.Fatalf("重启后同配置服务的挂起批准应继续生效，%v，%v", res, err)
		}
	})
}
