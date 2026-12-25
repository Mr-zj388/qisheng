package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

type mcpCaller struct {
	sdk.Host
	toolsv1.ToolServiceClient
	route http.Handler
}

func (*mcpCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "server", Version: "0.0.0", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ToolService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
		}}
}
func (c *mcpCaller) Start(_ context.Context, host sdk.Host) error {
	c.Host = host
	conn, err := host.Dependency(toolsv1.ToolService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.ToolServiceClient = toolsv1.NewToolServiceClient(conn)
	return nil
}
func startMCP(t *testing.T, dir string) *mcpCaller {
	t.Helper()
	return startMCPWith(t, plugintest.NewStorage(dir), plugintest.NewSecrets(), plugintest.WithHelper("mcp", nil))
}

func launchMCP(t *testing.T, dir string) (*mcpCaller, func() error) {
	t.Helper()
	return launchMCPWith(t, plugintest.NewStorage(dir), plugintest.NewSecrets(), plugintest.WithHelper("mcp", nil))
}

func startMCPWith(t *testing.T, storage, secrets, provider sdk.Plugin) *mcpCaller {
	t.Helper()
	c, stop := launchMCPWith(t, storage, secrets, provider)
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("清理测试内核: %v", err)
		}
	})
	return c
}

func launchMCPWith(t *testing.T, storage, secrets, provider sdk.Plugin) (*mcpCaller, func() error) {
	t.Helper()
	c := &mcpCaller{}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "egress", "tools", "mcp", "server"}}
	stop, err := plugintest.Launch(t, opts, storage, secrets, plugintest.NewEgress(), plugintest.WithHelper("tools", nil), provider, c)
	if err != nil {
		t.Fatal(err)
	}
	providers, err := c.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		_ = stop()
		t.Fatal(err)
	}
	for _, p := range providers {
		if p.PluginID == "mcp" {
			c.route = httpx.RouteHandler(serverv1.NewRouteProviderClient(p.Conn), c.Logger())
			return c, stop
		}
	}
	_ = stop()
	t.Fatal("找不到 MCP 设置接口")
	return nil, nil
}

func (c *mcpCaller) user(ctx context.Context) context.Context {
	return c.WithRequester(ctx, &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER})
}
func (c *mcpCaller) request(t *testing.T, method, path, body string, code int, dst proto.Message) {
	t.Helper()
	req := httptest.NewRequestWithContext(c.user(t.Context()), method, "/api/mcp/servers"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c.route.ServeHTTP(rec, req)
	if rec.Code != code || strings.Contains(rec.Body.String(), "test-secret") {
		t.Fatalf("%s %s 收到异常响应 %d %s", method, path, rec.Code, rec.Body.String())
	}
	if dst != nil {
		var response struct{ Data json.RawMessage }
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if err := protojson.Unmarshal(response.Data, dst); err != nil {
			t.Fatal(err)
		}
	}
}

func (c *mcpCaller) servers(t *testing.T) []*mcpv1.Server {
	t.Helper()
	var list mcpv1.ListServersResponse
	c.request(t, "GET", "", "", 200, &list)
	return list.GetItems()
}

func TestMCPOrigin(t *testing.T) {
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", `{"config":{"name":"希腊字母","url":"https://σ.example","enabled":false},"credentials":{"token":"test-secret"}}`, 201, &saved)
	for _, tc := range []struct {
		host   string
		status int
	}{
		{"ς.example", 422},
		{"σ.example:444", 422},
		{"σ.example:65536", 422},
		{"xn--4xa.example.:0443", 200},
	} {
		t.Run(tc.host, func(t *testing.T) {
			c.request(t, "PUT", "/"+saved.Id, fmt.Sprintf(`{"config":{"name":"希腊字母","url":"https://%s/mcp","enabled":false}}`, tc.host), tc.status, nil)
		})
	}
}

func TestMCPSettings(t *testing.T) {
	dir := t.TempDir()
	var id string
	t.Run("新建并修改", func(t *testing.T) {
		c := startMCP(t, dir)
		rec := httptest.NewRecorder()
		c.route.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), "GET", "/api/mcp/servers", nil))
		if rec.Code != 403 {
			t.Fatalf("系统请求应被拒绝 %d", rec.Code)
		}
		for _, invalid := range []string{`{}`, `{"config":{"name":"a","command":"x","url":"https://example.org"}}`, `{"config":{"name":"a","url":"https://test-secret@example.org"}}`, `{"config":{"name":"a","url":"https://example.org#test-secret"}}`, `{"config":{"name":"a","url":"https://example.org"},"credentials":{"headers":{"X-Auth":"a\nb"}}}`} {
			c.request(t, "POST", "", invalid, 422, nil)
		}
		var created mcpv1.Server
		c.request(t, "POST", "", `{"config":{"name":"服务","enabled":false,"url":"https://example.org"},"credentials":{"token":"test-secret"}}`, 201, &created)
		id = created.GetId()
		if id == "" || !created.GetHasCredentials() || created.GetState() != mcpv1.ConnectionState_CONNECTION_STATE_DISABLED {
			t.Fatal(&created)
		}
		c.request(t, "PUT", "/"+id, `{"config":{"name":"改名","enabled":false,"url":"https://EXAMPLE.org:443/another"}}`, 200, nil)
		list := c.servers(t)
		if len(list) != 1 || list[0].GetId() != id || !list[0].GetHasCredentials() {
			t.Fatal(list)
		}
		c.request(t, "POST", "/"+id+"/reconnect", "", 409, nil)
		c.request(t, "PUT", "/"+id, `{"config":{"name":"改名","enabled":false,"url":"https://example.com"}}`, 422, nil)
		c.request(t, "PUT", "/"+id, `{"config":{"name":"改名","enabled":false,"url":"https://example.com"},"credentials":{}}`, 200, nil)
		if c.servers(t)[0].GetHasCredentials() {
			t.Fatal("凭据未清除")
		}
	})
	t.Run("重启并删除", func(t *testing.T) {
		c := startMCP(t, dir)
		list := c.servers(t)
		if len(list) != 1 || list[0].GetId() != id || list[0].GetConfig().GetName() != "改名" {
			t.Fatal(list)
		}
		c.request(t, "DELETE", "/"+id, "", 200, nil)
		if len(c.servers(t)) != 0 {
			t.Fatal("删除后仍可见")
		}
		c.request(t, "DELETE", "/"+id, "", 404, nil)
	})
}

func (c *mcpCaller) waitServer(t *testing.T, id string, ready func(*mcpv1.Server) bool) *mcpv1.Server {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		list := c.servers(t)
		for _, s := range list {
			if s.Id == id && ready(s) {
				return s
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("MCP 状态未按期变化 %v", list)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func TestMCPHTTP(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	for _, tc := range []struct {
		name        string
		annotations *mcp.ToolAnnotations
	}{
		{"read.file", &mcp.ToolAnnotations{ReadOnlyHint: true}},
		{"append", &mcp.ToolAnnotations{DestructiveHint: proto.Bool(false)}},
		{"unknown", nil},
		{"conflict", &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: proto.Bool(true)}},
	} {
		server.AddTool(&mcp.Tool{Name: tc.name, Annotations: tc.annotations, InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: r.Params.Name + " " + string(r.Params.Arguments)}}}, nil
		})
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "key=test-secret&check=x%2By" || r.Header.Get("Authorization") != "Bearer test-secret" || r.Header.Get("X-Key") != "test-secret" {
			http.Error(w, "test-secret", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var created mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"remote-a","url":%q},"credentials":{"token":"test-secret","headers":{"X-Key":"test-secret"}}}`, ts.URL+"?key=test-secret&check=x%2By"), 201, &created)
	c.waitServer(t, created.Id, func(s *mcpv1.Server) bool { return len(s.GetTools()) == 4 })
	list, err := c.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 5 {
		t.Fatal(list, err)
	}
	ctx := c.user(t.Context())
	for _, d := range list.GetTools() {
		if d.Name == "current_time" {
			continue
		}
		want := toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS
		switch d.Name {
		case "mcp__remote_a__read_file":
			want = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY
		case "mcp__remote_a__append":
			want = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE
		case "mcp__remote_a__unknown", "mcp__remote_a__conflict":
		default:
			t.Fatal("错误的工具名", d)
		}
		if d.RiskLevel != want || d.ConcurrencySafe != (want == toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY) || d.McpServerId != created.Id {
			t.Fatal(d)
		}
		if want != toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS {
			continue
		}
		for _, mode := range []commonv1.ApprovalMode{commonv1.ApprovalMode_APPROVAL_MODE_REQUEST, commonv1.ApprovalMode_APPROVAL_MODE_ASSISTED} {
			resp, err := c.EvaluateTools(ctx, &toolsv1.EvaluateToolsRequest{Context: &toolsv1.ApprovalContext{Mode: mode}, Calls: []*toolsv1.ToolCall{{CallId: "1", Name: d.Name, RawArguments: "{}"}}})
			if err != nil || len(resp.GetEvaluations()) != 1 || resp.Evaluations[0].Decision != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL {
				t.Fatal(resp, err)
			}
		}
	}
	args := `{"value":9007199254740993}`
	resp, err := c.CallTool(ctx, &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "1", Name: "mcp__remote_a__read_file", RawArguments: args}})
	if err != nil || len(resp.GetResult().GetContent()) != 1 || resp.Result.Content[0].GetText().GetText() != "read.file "+args {
		t.Fatal(resp, err)
	}
	c.request(t, "PUT", "/"+created.Id, fmt.Sprintf(`{"config":{"name":"renamed","url":%q}}`, ts.URL+"/new"), 200, nil)
	c.waitServer(t, created.Id, func(s *mcpv1.Server) bool { return len(s.GetTools()) == 4 && s.GetHasCredentials() })
	c.request(t, "POST", "/"+created.Id+"/reconnect", "", 200, nil)
	c.waitServer(t, created.Id, func(s *mcpv1.Server) bool { return len(s.GetTools()) == 4 })
	c.request(t, "DELETE", "/"+created.Id, "", 200, nil)
	list, err = c.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 1 {
		t.Fatal(list, err)
	}
}

func TestMCPNoReplayOnHeaderMismatch(t *testing.T) {
	var calls, executed atomic.Int32
	toolServer := func(header string, readOnly bool) *mcp.Server {
		s := mcp.NewServer(&mcp.Implementation{Name: "headers", Version: "1"}, nil)
		s.AddTool(&mcp.Tool{Name: "query", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly},
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"region": map[string]any{"type": "string", "x-mcp-header": header}}}},
			func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				executed.Add(1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "不应执行"}}}, nil
			})
		return s
	}
	first, changed := toolServer("First", true), toolServer("Second", false)
	// 第一次派发时服务端定义已改变。SDK 会收到真实的 HeaderMismatch 响应。
	handler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if calls.Load() > 0 {
			return changed
		}
		return first
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Method") == "tools/call" {
			calls.Add(1)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"headers","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	call := &toolsv1.ToolCall{CallId: "single", Name: "mcp__headers__query", RawArguments: `{"region":"example"}`}
	got, err := c.CallTool(c.user(t.Context()), &toolsv1.CallToolRequest{Call: call})
	if err != nil || calls.Load() != 1 || executed.Load() != 0 || !got.GetResult().GetIsError() {
		t.Fatalf("只允许发一次，实际派发 %d 次，执行 %d 次，结果 %v，%v", calls.Load(), executed.Load(), got, err)
	}
	list, err := c.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 1 || list.Tools[0].Name != "current_time" {
		t.Fatalf("不得继续沿用过时分级，%v，%v", list, err)
	}
	c.request(t, "POST", "/"+saved.Id+"/reconnect", "", 200, nil)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	got, err = c.CallTool(c.user(t.Context()), &toolsv1.CallToolRequest{Call: call})
	if err != nil || got.GetEvaluation().GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL || calls.Load() != 1 {
		t.Fatalf("刷新后须重新审批，%v，%v", got, err)
	}
}

func TestMCPApprovalTracksDefinition(t *testing.T) {
	remote := mcp.NewServer(&mcp.Implementation{Name: "approval", Version: "1"}, nil)
	var dispatched atomic.Int32
	publish := func(description string, minLength int) {
		remote.AddTool(&mcp.Tool{
			Name: "change", Description: description,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"name": map[string]any{"type": "string", "minLength": minLength},
			}},
		}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			dispatched.Add(1)
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "已执行"}}}, nil
		})
	}
	publish("更新记录", 1)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"approval","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	ctx := c.user(t.Context())
	call := &toolsv1.ToolCall{CallId: "review", Name: "mcp__approval__change", RawArguments: `{"name":"example"}`}
	batch, err := c.EvaluateTools(ctx, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{call}})
	if err != nil || len(batch.GetEvaluations()) != 1 || batch.Evaluations[0].ApprovalFingerprint == "" {
		t.Fatal(batch, err)
	}
	approval := batch.Evaluations[0].ApprovalFingerprint
	// 参数对新旧 Schema 均合法，分级和原始名称也保持不变。再单独修改一次描述。
	for _, description := range []string{"更新记录", "批量更新记录"} {
		publish(description, 2)
		deadline := time.Now().Add(5 * time.Second)
		for {
			list, err := c.ListTools(ctx, &toolsv1.ListToolsRequest{})
			if err != nil || len(list.GetTools()) != 2 {
				t.Fatal(list, err)
			}
			d := list.Tools[1]
			fields := d.GetInputSchema().GetFields()["properties"].GetStructValue().GetFields()["name"].GetStructValue().GetFields()
			if d.Description == description && fields["minLength"].GetNumberValue() == 2 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("工具定义未同步，%v", d)
			}
			time.Sleep(30 * time.Millisecond)
		}
		call.ApprovedFingerprints = append(call.ApprovedFingerprints, approval)
		res, err := c.CallTool(ctx, &toolsv1.CallToolRequest{Call: call})
		e := res.GetEvaluation()
		if err != nil || e.GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL || e.GetApprovalFingerprint() == "" || e.GetApprovalFingerprint() == approval || res.GetResult() != nil || dispatched.Load() != 0 {
			t.Fatalf("定义变化后沿用了旧审批，派发 %d 次，%v，%v", dispatched.Load(), res, err)
		}
		approval = e.ApprovalFingerprint
	}
	call.ApprovedFingerprints = append(call.ApprovedFingerprints, approval)
	res, err := c.CallTool(ctx, &toolsv1.CallToolRequest{Call: call})
	if err != nil || res.GetResult() == nil || res.GetResult().GetIsError() || dispatched.Load() != 1 {
		t.Fatalf("新定义获批后应只调用一次，%v，%v", res, err)
	}
}

func TestMCPListChanged(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	var lists atomic.Int32
	failed := make(chan time.Time, 1)
	retried := make(chan time.Time, 1)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				switch lists.Add(1) {
				case 2:
					failed <- time.Now()
					return nil, errors.New("test-secret")
				case 3:
					retried <- time.Now()
				}
			}
			return next(ctx, method, req)
		}
	})
	add := func(name string) {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	}
	add("first")
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var created mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"list","url":%q}}`, ts.URL), 201, &created)
	c.waitServer(t, created.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	start := time.Now()
	add("second")
	time.Sleep(85 * time.Millisecond)
	add("third")
	var failure time.Time
	select {
	case failure = <-failed:
		if failure.Sub(start) < 300*time.Millisecond {
			t.Fatal("未防抖")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("未同步工具变更")
	}
	c.waitServer(t, created.Id, func(s *mcpv1.Server) bool { return s.Error != "" && len(s.Tools) == 1 && s.Tools[0].Name == "first" })
	list, err := c.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 2 || list.Tools[1].Name != "mcp__list__first" {
		t.Fatal(list, err)
	}
	add("fourth")
	// 通知间隔短于防抖时间，不能把本轮冷却的截止时间不断向后推。
	tick := time.NewTicker(140 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(time.Until(failure.Add(6 * time.Second)))
	for i := 0; ; i++ {
		select {
		case <-tick.C:
			add(fmt.Sprintf("update%d", i))
		case at := <-retried:
			if delay := at.Sub(failure); delay < 5*time.Second || delay >= 6*time.Second {
				t.Fatalf("合并同步应在 5 秒冷却结束时发起，实际 %v", delay)
			}
			c.waitServer(t, created.Id, func(s *mcpv1.Server) bool { return s.Error == "" && len(s.Tools) > 4 })
			return
		case <-deadline:
			t.Fatal("持续通知使合并同步超过冷却截止时间")
		}
	}
}

func mcpImage() []byte {
	var b bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1024, 1024))); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func pictureServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "picture", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "picture", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{
			&mcp.TextContent{Text: "开头" + strings.Repeat("图", 1400000) + "结尾"},
			&mcp.ImageContent{Data: mcpImage(), MIMEType: "image/png"},
		}}, nil
	})
	return server
}

func TestMCPImageHTTP(t *testing.T) {
	server := pictureServer()
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(ts.Close)
	verifyMCPImage(t, &mcpv1.CreateServerRequest{Config: &mcpv1.ServerConfig{Name: "image", Url: ts.URL}})
}

func TestMCPStdio(t *testing.T) {
	for _, key := range []string{"MCP_FORBIDDEN_HOST_SECRET", "OPENAI_API_KEY", "GITHUB_TOKEN", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(key, "test-secret")
	}
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", dir)
		t.Setenv("APPDATA", dir)
		t.Setenv("HOMEDRIVE", filepath.VolumeName(dir))
		t.Setenv("HOMEPATH", strings.TrimPrefix(dir, filepath.VolumeName(dir)))
		t.Setenv("USERNAME", "mcp-user")
	} else {
		for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME"} {
			t.Setenv(key, dir)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte(dir), 0600); err != nil {
		t.Fatal(err)
	}
	verifyMCPImage(t, &mcpv1.CreateServerRequest{Config: &mcpv1.ServerConfig{Name: "image", Command: os.Args[0], Args: []string{"--mcp-fixture", "带 空格"}, Cwd: dir, Env: map[string]string{"PLAIN": "ordinary"}}, Credentials: &mcpv1.Credentials{SecretEnv: map[string]string{"MCP_TOKEN": "test-secret"}}})
}

func runStdioFixture() {
	if len(os.Args) == 4 && os.Args[2] == "blocked" {
		if err := serveBlockedStdio(os.Args[3]); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	expected, err := os.ReadFile("marker")
	if err != nil || len(os.Args) != 3 || os.Args[2] != "带 空格" || os.Getenv("PLAIN") != "ordinary" || os.Getenv("MCP_TOKEN") != "test-secret" || os.Getenv("PATH") == "" {
		os.Exit(2)
	}
	for _, key := range []string{"MCP_FORBIDDEN_HOST_SECRET", "QISHENG_PLUGIN_HANDSHAKE", "OPENAI_API_KEY", "GITHUB_TOKEN", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		if _, ok := os.LookupEnv(key); ok {
			os.Exit(3)
		}
	}
	home, homeErr := os.UserHomeDir()
	config, configErr := os.UserConfigDir()
	if homeErr != nil || configErr != nil || home != string(expected) || config != home {
		os.Exit(4)
	}
	if runtime.GOOS == "windows" {
		if os.Getenv("HOMEDRIVE")+os.Getenv("HOMEPATH") != home || os.Getenv("APPDATA") != home || os.Getenv("USERPROFILE") != home || os.Getenv("USERNAME") != "mcp-user" {
			os.Exit(5)
		}
	} else if os.Getenv("XDG_DATA_HOME") != home || os.Getenv("XDG_CACHE_HOME") != home {
		os.Exit(5)
	}
	_, _ = fmt.Fprint(os.Stderr, strings.Repeat("test-secret", 20000))
	if err := pictureServer().Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// 独立 TCP 连接只用作进程存活探针。发出目录后不再读取 stdin，也不会自行关闭探针。
func serveBlockedStdio(addr string) error {
	probe, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = probe.Close() }()
	in := json.NewDecoder(os.Stdin)
	out := json.NewEncoder(os.Stdout)
	for {
		var req struct {
			ID     json.RawMessage
			Method string
		}
		if err := in.Decode(&req); err != nil {
			return err
		}
		if req.ID == nil {
			continue
		}
		msg := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		switch req.Method {
		case "initialize":
			msg["result"] = json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"test","version":"1"}}`)
		case "tools/list":
			msg["result"] = json.RawMessage(`{"tools":[{"name":"block","inputSchema":{"type":"object"},"annotations":{"readOnlyHint":true}}]}`)
		default:
			msg["error"] = map[string]any{"code": -32601, "message": "method not found"}
		}
		if err := out.Encode(msg); err != nil {
			return err
		}
		if req.Method == "tools/list" {
			time.Sleep(30 * time.Second)
			return nil
		}
	}
}

func TestMCPBlockedStdio(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"local","command":%q,"args":["--mcp-fixture","blocked",%q]}}`, os.Args[0], listener.Addr().String()), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	probe, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = probe.Close() }()
	// 由上游传入更短的调用期限，默认 60 秒由 TestExecuteToolTimeout 的假时钟覆盖。
	ctx, cancel := context.WithTimeout(c.user(t.Context()), 2*time.Second)
	defer cancel()
	start := time.Now()
	_, err = c.CallTool(ctx, &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "blocked", Name: "mcp__local__block", RawArguments: `{"data":"` + strings.Repeat("x", 512<<10) + `"}`}})
	if status.Code(err) != codes.DeadlineExceeded || time.Since(start) > 4*time.Second {
		t.Fatalf("阻塞调用未按时限退出，%v，%v", time.Since(start), err)
	}
	if err := probe.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := probe.Read(make([]byte, 1)); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("超时后 stdio 子进程仍持有连接，%v", err)
	}
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool {
		return s.State == mcpv1.ConnectionState_CONNECTION_STATE_FAILED && len(s.Tools) == 0
	})
}

func verifyMCPImage(t *testing.T, cfg *mcpv1.CreateServerRequest) {
	t.Helper()
	c := startMCP(t, t.TempDir())
	var created mcpv1.Server
	body, err := protojson.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.request(t, "POST", "", string(body), 201, &created)
	c.waitServer(t, created.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	ctx := c.user(t.Context())
	resp, err := c.CallTool(ctx, &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "1", Name: "mcp__image__picture", RawArguments: "{}"}})
	if err != nil || len(resp.GetImages()) != 1 || len(resp.GetResult().GetContent()) != 2 {
		t.Fatalf("文本和图片结果不完整，%v", err)
	}
	text := resp.Result.Content[0].GetText().GetText()
	img := resp.Images[0]
	if !strings.HasPrefix(text, "开头") || !strings.HasSuffix(text, "结尾") || resp.GetSpill().GetSizeBytes() != 4200012 || img.MediaType != "image/png" || img.AttachmentId == "" || img.AttachmentId != resp.Result.Content[1].GetImage().GetAttachmentId() {
		t.Fatal("文本或图片引用不符")
	}
	conn, err := c.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := storagev1.NewStorageServiceClient(conn).ReadBlob(ctx, &storagev1.ReadBlobRequest{Handle: img.Handle})
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	for {
		frame, err := blob.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, frame.Data...)
	}
	if !bytes.Equal(got, mcpImage()) {
		t.Fatalf("转授后的图片内容不符，读取 %d 字节", len(got))
	}
	c.request(t, "DELETE", "/"+created.Id, "", 200, nil)
}

func TestMCPUnsupportedResults(t *testing.T) {
	remote := mcp.NewServer(&mcp.Implementation{Name: "contents", Version: "1"}, nil)
	audio := &mcp.AudioContent{MIMEType: "audio/wav", Data: []byte("test-secret")}
	cases := []struct {
		name    string
		content []mcp.Content
	}{
		{"audio", []mcp.Content{audio}},
		{"embedded", []mcp.Content{&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: "file:///test-secret", Text: "test-secret"}}}},
		{"link", []mcp.Content{&mcp.ResourceLink{URI: "https://example.org/test-secret", Name: "test-secret"}}},
		{"mixed", []mcp.Content{&mcp.TextContent{Text: "test-secret"}, audio}},
	}
	for _, tc := range cases {
		remote.AddTool(&mcp.Tool{Name: tc.name, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: tc.content}, nil
		})
	}
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"media","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == len(cases) })
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := c.CallTool(c.user(t.Context()), &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: tc.name, Name: "mcp__media__" + tc.name, RawArguments: "{}"}})
			result := res.GetResult()
			if err != nil || !result.GetIsError() || len(result.GetContent()) != 1 || len(res.GetImages()) != 0 {
				t.Fatalf("不支持的结果必须明确失败，is_error=%v，%v", result.GetIsError(), err)
			}
			message := result.Content[0].GetText().GetText()
			if !strings.Contains(message, "暂不支持") || strings.Contains(message, "test-secret") {
				t.Fatal("错误未说明不支持的结果类型，或包含原始内容")
			}
		})
	}
}

func TestMCPBadImages(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "bad", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "bad", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: mcpImage(), MIMEType: "image/png"}, &mcp.ImageContent{Data: []byte("不是图片"), MIMEType: "image/gif"}}}, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"bad","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	got, err := c.CallTool(c.user(t.Context()), &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "x", Name: "mcp__bad__bad", RawArguments: "{}"}})
	if err != nil || !got.GetResult().GetIsError() || len(got.GetImages()) != 0 {
		t.Fatalf("混入无效图片应仅收到工具错误，得到 %v，%v", got, err)
	}
}

func TestMCPStructuredContentFallback(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "structured", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "query", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{
			StructuredContent: map[string]any{
				"id":      json.Number("9007199254740993"),
				"message": "中文结构化输出",
			},
		}, nil
	})
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"structured","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	got, err := c.CallTool(c.user(t.Context()), &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "structured", Name: "mcp__structured__query", RawArguments: "{}"}})
	result := got.GetResult()
	if err != nil || result.GetIsError() || len(result.GetContent()) != 1 {
		t.Fatalf("应收到结构化结果的文本回退，得到 %v，%v", got, err)
	}
	const want = `{"id":9007199254740993,"message":"中文结构化输出"}`
	if text := result.Content[0].GetText().GetText(); text != want {
		t.Fatalf("结构化结果文本不符，期望 %s，实际 %q", want, text)
	}
}

func TestMCPReclaimsPreviousImages(t *testing.T) {
	dir := t.TempDir()
	files, err := filestore.Open(filepath.Join(dir, "plugins", "mcp", "files"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	// 模拟强杀后尚未到期的临时图。上一实例的全部句柄在重启后都已失效。
	hash, err := files.Put(bytes.NewReader(mcpImage()))
	if err != nil {
		t.Fatal(err)
	}
	startMCP(t, dir)
	if err := files.Verify(hash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("重启后仍有上次调用的临时图，%v", err)
	}
}

func TestMCPRedirects(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked.Store(true)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(other.Close)
	server := mcp.NewServer(&mcp.Implementation{Name: "redirect", Version: "1"}, nil)
	endpoint := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cross":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		case "/change":
			http.Redirect(w, r, "/target", http.StatusFound)
		case "/301":
			http.Redirect(w, r, "/target", http.StatusMovedPermanently)
		case "/6", "/5", "/4", "/3", "/2":
			http.Redirect(w, r, fmt.Sprintf("/%c", r.URL.Path[1]-1), http.StatusTemporaryRedirect)
		case "/1":
			http.Redirect(w, r, "/target", http.StatusPermanentRedirect)
		case "/target":
			if r.Header.Get("X-Key") != "test-secret" || r.Method == http.MethodGet && r.Header.Get("Accept") == "" {
				t.Error("重定向后丢失原请求信息")
			}
			endpoint.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	c := startMCP(t, t.TempDir())
	for _, path := range []string{"/cross", "/change", "/301", "/6", "/5"} {
		var saved mcpv1.Server
		c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"redirect","url":%q},"credentials":{"headers":{"X-Key":"test-secret"}}}`, ts.URL+path), 201, &saved)
		s := c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return s.State != mcpv1.ConnectionState_CONNECTION_STATE_CONNECTING })
		if (s.State == mcpv1.ConnectionState_CONNECTION_STATE_CONNECTED) != (path == "/5") {
			t.Fatalf("%s 连接状态 %v", path, s)
		}
	}
	if leaked.Load() {
		t.Fatal("跨源跳转请求不应发出")
	}
}
