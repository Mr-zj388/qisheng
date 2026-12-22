package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/tools"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"tools":           func(json.RawMessage) (sdk.Plugin, error) { return tools.New("0.0.0"), nil },
		"cancel-on-spill": func(json.RawMessage) (sdk.Plugin, error) { return tools.NewCancelOnSpillPlugin(), nil },
	})
}

type observer struct {
	sdk.Host
	toolsv1.ToolServiceClient
	toolsv1.ApprovalRuleServiceClient
}

func (*observer) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "server", Version: "0.0.0", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: toolsv1.ToolService_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ApprovalRuleService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
	}
}

func (o *observer) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(toolsv1.ToolService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	o.Host = host
	o.ToolServiceClient = toolsv1.NewToolServiceClient(conn)
	rules, err := host.Dependency(toolsv1.ApprovalRuleService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	o.ApprovalRuleServiceClient = toolsv1.NewApprovalRuleServiceClient(rules)
	return nil
}

func start(t *testing.T, dir string, providers ...sdk.Plugin) *observer {
	t.Helper()
	o := &observer{}
	ids := []string{"storage", "tools", "server"}
	for _, p := range providers {
		ids = append(ids, p.Manifest().GetId())
	}
	plugins := append(providers, plugintest.NewStorage(dir), plugintest.WithHelper("tools", nil), o)
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: ids}, plugins...); err != nil {
		t.Fatal(err)
	}
	if o.Host == nil {
		t.Fatal("测试调用方未就绪")
	}
	return o
}

func TestCurrentTime(t *testing.T) {
	client := start(t, t.TempDir())
	list, err := client.ListTools(t.Context(), &toolsv1.ListToolsRequest{})
	if err != nil || len(list.GetTools()) != 1 {
		t.Fatalf("工具列表 %v，%v", list, err)
	}
	tool := list.GetTools()[0]
	if tool.GetName() != "current_time" || tool.GetRiskLevel() != toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY || !tool.GetConcurrencySafe() {
		t.Fatal(tool)
	}
	result, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "t1", Name: "current_time", RawArguments: "{}"}})
	if err != nil || result.GetResult().GetCallId() != "t1" || result.GetResult().GetIsError() || len(result.GetResult().GetContent()) != 1 {
		t.Fatalf("时间调用 %v，%v", result, err)
	}
	text := result.GetResult().GetContent()[0].GetText().GetText()
	stamp, zone, ok := strings.Cut(text, " ")
	got, err := time.Parse(time.RFC3339, stamp)
	if !ok || zone == "" || err != nil || time.Since(got).Abs() > time.Minute {
		t.Fatalf("本机时间与时区 %s，%v", text, err)
	}
}
