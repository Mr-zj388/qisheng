package tools_test

import (
	"testing"

	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	domain   = toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_DOMAIN
	specific = toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_TOOL
	server   = toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_MCP_SERVER
)

func evaluatedRule(t *testing.T, client *observer, c *toolsv1.ToolCall) *toolsv1.CreateApprovalRuleRequest {
	t.Helper()
	batch, err := client.EvaluateTools(client.user(t), &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{c}})
	if err != nil || len(batch.GetEvaluations()) != 1 || batch.GetEvaluations()[0].GetDecision() != wait {
		t.Fatal(batch, err)
	}
	return &toolsv1.CreateApprovalRuleRequest{Scope: specific, Target: c.GetName(), ToolSource: batch.GetEvaluations()[0].GetToolSource()}
}

func TestPersistentApprovalRules(t *testing.T) {
	dir := t.TempDir()
	startup := func(t *testing.T) *observer {
		danger := external("delete")
		danger.RiskLevel = 0
		return start(t, dir, actions(), web(), mcp(danger))
	}
	var ids []string
	t.Run("仅用户能添加", func(t *testing.T) {
		client := startup(t)
		user := client.user(t)
		for _, rule := range []*toolsv1.CreateApprovalRuleRequest{
			{Scope: domain, Target: "BÜCHER.DE."},
			evaluatedRule(t, client, call("demo_write")),
			{Scope: server, Target: "server-id"},
			evaluatedRule(t, client, fetch(secretURL)),
			{Scope: domain, Target: "127.0.0.1"},
		} {
			if _, err := client.CreateApprovalRule(t.Context(), rule); status.Code(err) != codes.PermissionDenied {
				t.Fatalf("非用户写入 %v", err)
			}
			resp, err := client.CreateApprovalRule(user, rule)
			if err != nil || resp.GetRule().GetId() == "" {
				t.Fatalf("添加规则 %v，%v", resp, err)
			}
			ids = append(ids, resp.GetRule().GetId())
		}
		for _, bad := range []string{"", "*.test", "http://secret.test/private", "example.test:443", "foo/bar", "@example.org"} {
			if _, err := client.CreateApprovalRule(user, &toolsv1.CreateApprovalRuleRequest{Scope: domain, Target: bad}); status.Code(err) != codes.InvalidArgument {
				t.Fatalf("无效域名 %s，%v", bad, err)
			}
		}
	})
	t.Run("重启后生效且可撤销", func(t *testing.T) {
		client := startup(t)
		user := client.user(t)
		saved, err := client.ListApprovalRules(user, &toolsv1.ListApprovalRulesRequest{})
		if err != nil || len(saved.GetRules()) != 5 {
			t.Fatal(saved, err)
		}
		check := func(allowed, unknown toolsv1.ApprovalDecision, interactive bool) {
			ctx := t.Context()
			if interactive {
				ctx = user
			}
			batch, err := client.EvaluateTools(ctx, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{
				call("demo_write"), call("mcp__my_server__delete"), fetch("https://xn--bcher-kva.de:8443/page"), fetch("https://127.0.0.1/"), fetch("https://shop.bücher.de"), fetch(secretURL), fetch("https://127.0.0.2"),
			}})
			if err != nil || len(batch.GetEvaluations()) != 7 {
				t.Fatal(batch, err)
			}
			for i, want := range []toolsv1.ApprovalDecision{allowed, allowed, allowed, allowed, unknown, unknown, unknown} {
				if batch.GetEvaluations()[i].GetDecision() != want {
					t.Fatalf("第 %d 项应为 %v，得到 %v", i, want, batch)
				}
			}
		}
		check(allow, deny, false)
		check(allow, wait, true)
		for _, id := range ids {
			req := &toolsv1.DeleteApprovalRuleRequest{Id: id}
			if _, err := client.DeleteApprovalRule(t.Context(), req); status.Code(err) != codes.PermissionDenied {
				t.Fatalf("非用户撤销 %v", err)
			}
			if _, err := client.DeleteApprovalRule(user, req); err != nil {
				t.Fatal(err)
			}
		}
		check(deny, deny, false)
		check(wait, wait, true)
	})
}

func TestMCPToolRuleBindsOriginalIdentity(t *testing.T) {
	p := mcp(external("do-it"))
	p.tools[0].RiskLevel = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS
	client := start(t, t.TempDir(), p)
	user := client.user(t)
	name := "mcp__my_server__do_it"
	req := &toolsv1.CallToolRequest{Call: call(name)}
	if _, err := client.CreateApprovalRule(user, evaluatedRule(t, client, req.Call)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		server, original string
		want             toolsv1.ApprovalDecision
	}{
		{"server-id", "do-it", allow}, {"other", "do-it", deny}, {"server-id", "do.it", deny},
	} {
		p.tools[0].McpServerId = tc.server
		p.tools[0].Name = tc.original
		response, err := client.CallTool(t.Context(), req)
		if err != nil || response.GetEvaluation().GetDecision() != tc.want {
			t.Fatal(response, err)
		}
	}
}

func TestRuleRejectsChangedSourceDuringApproval(t *testing.T) {
	tool := external("do-it")
	tool.RiskLevel = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS
	client := start(t, t.TempDir(), mcp(tool))
	user := client.user(t)
	c := call("mcp__my_server__do_it")
	rule := evaluatedRule(t, client, c)
	if rule.GetToolSource().GetProviderId() != "mcp" || rule.GetToolSource().GetMcpServerId() != "server-id" || rule.GetToolSource().GetOriginalName() != "do-it" {
		t.Fatal(rule)
	}
	if _, err := client.CreateApprovalRule(user, &toolsv1.CreateApprovalRuleRequest{Scope: specific, Target: c.GetName()}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("不得仅按展示名放行，得到 %v", err)
	}
	tool.Name = "do.it"
	if _, err := client.CreateApprovalRule(user, rule); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("审批时的工具已被替换，创建规则应拒绝，得到 %v", err)
	}
	result, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: c})
	if err != nil || result.GetEvaluation().GetDecision() != deny {
		t.Fatalf("替换工具不应获自动放行 %v，%v", result, err)
	}
}
