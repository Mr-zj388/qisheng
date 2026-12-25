package tools_test

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type provider struct {
	sdk.Host
	toolsv1.UnimplementedToolProviderServer
	id          string
	declaration *structpb.Struct
	tools       []*toolsv1.ToolDefinition
	describeErr error
	run         func(toolsv1.ToolProvider_ExecuteToolServer, *toolsv1.Execution) error
}

func (p *provider) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: p.id, Version: "0.0.0",
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: toolsv1.ToolProvider_ServiceDesc.ServiceName, Declaration: p.declaration}},
	}
}

func (p *provider) Start(_ context.Context, h sdk.Host) error {
	p.Host = h
	toolsv1.RegisterToolProviderServer(h, p)
	return nil
}

func (p *provider) Describe(context.Context, *toolsv1.DescribeRequest) (*toolsv1.DescribeResponse, error) {
	return &toolsv1.DescribeResponse{Tools: p.tools}, p.describeErr
}

func (p *provider) ExecuteTool(stream toolsv1.ToolProvider_ExecuteToolServer) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	if p.run != nil {
		return p.run(stream, req.GetStart())
	}
	return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: req.GetStart().GetName() + " " + req.GetStart().GetRawArguments()}})
}

func definition(name string) *toolsv1.ToolDefinition {
	schema, _ := structpb.NewStruct(map[string]any{"type": "object"})
	return &toolsv1.ToolDefinition{Name: name, InputSchema: schema, RiskLevel: toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY}
}

func static(id string, tools ...*toolsv1.ToolDefinition) *provider {
	var names []any
	for _, tool := range tools {
		names = append(names, tool.GetName())
	}
	declaration, _ := structpb.NewStruct(map[string]any{"toolNames": names})
	return &provider{id: id, declaration: declaration, tools: tools}
}

func TestManifestAtRegistration(t *testing.T) {
	t.Run("伪造前缀", func(t *testing.T) {
		// 声明和工具均与真正的 MCP 提供方一致，只改变内核标记的插件身份。
		p := mcp(external("x"))
		p.id = "demo"
		client := start(t, t.TempDir(), p)
		list, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
		if app, ok := errs.FromGRPC(err); !ok || app.Code != "TOOL_DECLARATION_INVALID" {
			t.Fatalf("非 mcp 插件不能使用 mcp__ 前缀，得到 %v，%v", list, err)
		}
	})
	for _, tc := range []struct {
		name  string
		level toolsv1.ToolRiskLevel
	}{
		{"写工具声明动态目的地", toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE},
		{"危险工具声明动态目的地", toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := definition("demo_send")
			d.RiskLevel = tc.level
			d.DestinationParameter = "url"
			client := start(t, t.TempDir(), static("demo", d))
			if _, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{}); err == nil {
				t.Fatalf("%s 应在注册时被拒绝", tc.name)
			} else if app, ok := errs.FromGRPC(err); !ok || app.Code != "TOOL_DECLARATION_INVALID" {
				t.Fatalf("期待 TOOL_DECLARATION_INVALID，实际 %v", err)
			}
		})
	}
	for _, tc := range []struct {
		name        string
		declaration map[string]any
		tool, code  string
	}{
		{"跨插件名称", map[string]any{"toolNames": []any{"web_fetch"}}, "web_fetch", "TOOL_DECLARATION_INVALID"},
		{"不完整插件前缀", map[string]any{"toolNames": []any{"demo2_fetch"}}, "demo2_fetch", "TOOL_DECLARATION_INVALID"},
		{"连续下划线", map[string]any{"toolNames": []any{"demo__bad"}}, "demo__bad", "TOOL_DECLARATION_INVALID"},
		{"结尾下划线", map[string]any{"toolNames": []any{"demo_bad_"}}, "demo_bad_", "TOOL_DECLARATION_INVALID"},
		{"空分段", map[string]any{"toolNames": []any{"demo__bad_"}}, "demo__bad_", "TOOL_DECLARATION_INVALID"},
		{"缺少声明", nil, "demo_test", "TOOL_DECLARATION_INVALID"},
		{"越权", map[string]any{"toolNames": []any{"demo_test"}}, "demo_test_extra", "TOOL_UNDECLARED"},
		{"静态占用保留名", map[string]any{"toolNames": []any{"mcp__a__b"}}, "mcp__a__b", "TOOL_DECLARATION_INVALID"},
		{"绕过声明", map[string]any{"toolNames": []any{"demo_test"}, "prefix": "other"}, "demo_test", "TOOL_DECLARATION_INVALID"},
		{"内置重名", map[string]any{"toolNames": []any{"current_time"}}, "current_time", "TOOL_NAME_CONFLICT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := static("demo", definition(tc.tool))
			p.declaration, _ = structpb.NewStruct(tc.declaration)
			client := start(t, t.TempDir(), p)
			_, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
			if app, ok := errs.FromGRPC(err); !ok || app.Code != tc.code {
				t.Fatalf("期待 %s，实际 %v", tc.code, err)
			}
		})
	}
}

func external(name string) *toolsv1.ToolDefinition {
	d := definition(name)
	d.McpServerId = "server-id"
	d.McpServerName = "my-server"
	return d
}

func TestExternalProviderFailureIsIsolated(t *testing.T) {
	p := mcp()
	p.describeErr = errors.New("外部服务不可用")
	client := start(t, t.TempDir(), p, static("demo", definition("demo_ok")))
	list, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 2 {
		t.Fatalf("读取目录失败 %v，%v", list, err)
	}
	for _, name := range []string{"current_time", "demo_ok"} {
		resp, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call(name)})
		if err != nil || resp.GetResult() == nil || resp.GetResult().GetIsError() {
			t.Fatalf("%s 调用失败 %v，%v", name, resp, err)
		}
	}
}

func mcp(tools ...*toolsv1.ToolDefinition) *provider {
	declaration, _ := structpb.NewStruct(map[string]any{"prefix": "mcp__"})
	return &provider{id: "mcp", declaration: declaration, tools: tools}
}

func TestExternalNames(t *testing.T) {
	longName := strings.Repeat("tool", 30)
	p := mcp(external("get.time"), external("get-time"), external(longName), external("get.time"), external("current_time"))
	client := start(t, t.TempDir(), p)
	list, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 4 {
		t.Fatalf("应跳过重复与保留名 %v，%v", list, err)
	}
	got := map[string]bool{}
	for _, d := range list.GetTools() {
		if d.GetName() == "current_time" {
			continue
		}
		if len(d.GetName()) > 64 || !regexp.MustCompile("^mcp__my_server__[a-zA-Z0-9_]+$").MatchString(d.GetName()) {
			t.Fatal(d)
		}
		result, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "x", Name: d.GetName(), RawArguments: "{}"}})
		if err != nil || len(result.GetResult().GetContent()) == 0 {
			t.Fatalf("调用失败 %v，%v", result, err)
		}
		got[result.GetResult().GetContent()[0].GetText().GetText()] = true
	}
	if !got["get.time {}"] || !got["get-time {}"] || !got[longName+" {}"] {
		t.Fatal(got)
	}
	slices.Reverse(p.tools)
	again, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || !proto.Equal(list, again) {
		t.Fatalf("目录顺序影响了规范名 %v，%v", again, err)
	}
}

func TestLongExternalServerName(t *testing.T) {
	tool := external("status")
	tool.McpServerName = strings.Repeat("host", 20)
	client := start(t, t.TempDir(), mcp(tool))
	list, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 2 {
		t.Fatal(list, err)
	}
	name := list.GetTools()[1].GetName()
	if len(name) > 64 || !regexp.MustCompile("^mcp__[a-z]+__status_[0-9a-f]{12}$").MatchString(name) {
		t.Fatalf("长服务名截掉了工具名或冲突后缀 %s", name)
	}
}

func invalidPatternTool() *toolsv1.ToolDefinition {
	d := external("invalid_pattern")
	d.InputSchema, _ = structpb.NewStruct(map[string]any{
		"type": "object", "properties": map[string]any{"value": map[string]any{"type": "string", "pattern": "^(?!x)"}},
	})
	return d
}

func TestInvalidExternalToolIsIsolated(t *testing.T) {
	missing := external("missing_id")
	missing.McpServerId = ""
	for _, bad := range []*toolsv1.ToolDefinition{invalidPatternTool(), missing, external("mcp__forged")} {
		t.Run(bad.GetName(), func(t *testing.T) {
			client := start(t, t.TempDir(), mcp(bad, external("good")))
			list, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
			if err != nil || len(list.GetTools()) != 2 {
				t.Fatalf("应保留时间工具和可用的外部工具 %v，%v", list, err)
			}
			for i, name := range []string{"current_time", "mcp__my_server__good"} {
				if list.GetTools()[i].GetName() != name {
					t.Fatal(list)
				}
				response, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call(name)})
				if err != nil || response.GetResult() == nil || response.GetResult().GetIsError() {
					t.Fatalf("工具 %s 不能调用 %v，%v", name, response, err)
				}
			}
		})
	}
}
