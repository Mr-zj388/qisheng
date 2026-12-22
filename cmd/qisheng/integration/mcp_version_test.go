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
	gate, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	remote := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	var dispatched atomic.Int32
	publish := func(description string, minLength int) {
		remote.AddTool(&mcp.Tool{Name: "change", Description: description, InputSchema: map[string]any{
			"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string", "minLength": minLength}},
		}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			dispatched.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "不应执行"}}}, nil
		})
	}
	publish("旧定义", 1)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
	t.Cleanup(ts.Close)
	c := startMCPWith(t, plugintest.NewStorage(t.TempDir()), plugintest.NewSecrets(), plugintest.WithHelper("mcp-paused", gate.Addr().String()))
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"gate","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	ctx, cancel := context.WithTimeout(c.user(t.Context()), 20*time.Second)
	defer cancel()
	call := &toolsv1.ToolCall{CallId: "window", Name: "mcp__gate__change", RawArguments: `{"name":"example"}`}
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
	// 进入 ExecuteTool 表明 CallTool 已按旧定义完成复核。确认新定义已要求重审后，才继续原请求。
	publish("新定义", 2)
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
	if _, err = conn.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	e := res.GetEvaluation()
	if callErr != nil || e.GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY || e.GetErrorCode() != "TOOL_DEFINITION_CHANGED" || !res.GetResult().GetIsError() || dispatched.Load() != 0 {
		t.Fatalf("执行前版本失效应拒绝派发，实际派发 %d 次，%v，%v", dispatched.Load(), res, callErr)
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
