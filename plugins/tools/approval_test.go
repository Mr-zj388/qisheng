package tools_test

import (
	"context"
	"strconv"
	"testing"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
)

const (
	ask      = commonv1.ApprovalMode_APPROVAL_MODE_REQUEST
	assisted = commonv1.ApprovalMode_APPROVAL_MODE_ASSISTED
	full     = commonv1.ApprovalMode_APPROVAL_MODE_FULL_ACCESS
	allow    = toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW
	wait     = toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL
	deny     = toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY
)

func (o *observer) user(t *testing.T) context.Context {
	return o.WithRequester(t.Context(), &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER})
}

func actions() *provider {
	write, danger := definition("demo_write"), definition("demo_danger")
	write.RiskLevel = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE
	danger.RiskLevel = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS
	return static("demo", definition("demo_read"), write, danger)
}

func call(name string) *toolsv1.ToolCall {
	return &toolsv1.ToolCall{CallId: name + "-1", Name: name, RawArguments: "{}"}
}

func TestRiskAndApproval(t *testing.T) {
	client := start(t, t.TempDir(), actions())
	user := client.user(t)
	for _, tc := range []struct {
		mode          commonv1.ApprovalMode
		write, danger toolsv1.ApprovalDecision
	}{
		{0, wait, wait}, {ask, wait, wait}, {assisted, allow, wait}, {full, allow, allow},
	} {
		calls := []*toolsv1.ToolCall{call("demo_read"), call("demo_write"), call("demo_danger")}
		run := &toolsv1.ApprovalContext{Mode: tc.mode}
		batch, err := client.EvaluateTools(user, &toolsv1.EvaluateToolsRequest{Context: run, Calls: calls})
		if err != nil || len(batch.GetEvaluations()) != 3 {
			t.Fatalf("批量评估 %v，%v", batch, err)
		}
		for i, want := range []toolsv1.ApprovalDecision{allow, tc.write, tc.danger} {
			e := batch.GetEvaluations()[i]
			if e.GetCallId() != calls[i].GetCallId() || e.GetDecision() != want || e.GetConcurrencySafe() {
				t.Fatalf("%v 的 %v，应为 %v", tc.mode, e, want)
			}
			req := &toolsv1.CallToolRequest{Context: run, Call: calls[i]}
			response, err := client.CallTool(user, req)
			if err != nil || response.GetEvaluation().GetDecision() != want || (response.GetResult() != nil) != (want == allow) {
				t.Fatalf("执行前复核 %v，%v", response, err)
			}
			if want != wait {
				continue
			}
			req.Call.ApprovedFingerprints = []string{e.GetApprovalFingerprint()}
			result, err := client.CallTool(user, req)
			if err != nil || result.GetEvaluation().GetDecision() != allow || result.GetResult() == nil {
				t.Fatalf("已批准 %v，%v", result, err)
			}
			system, err := client.CallTool(t.Context(), req)
			if err != nil || system.GetEvaluation().GetDecision() != deny || !system.GetResult().GetIsError() {
				t.Fatalf("自动化不能套用交互批准 %v，%v", system, err)
			}
		}
	}
}

func TestToolArguments(t *testing.T) {
	client := start(t, t.TempDir(), actions())
	var calls []*toolsv1.ToolCall
	for i, raw := range []string{"", "null", "[]", "{", "{\"unexpected\":1}", "{}", "{}"} {
		c := call("current_time")
		c.CallId = strconv.Itoa(i)
		c.RawArguments = raw
		calls = append(calls, c)
	}
	calls[5].Name = "unknown"
	response, err := client.EvaluateTools(client.user(t), &toolsv1.EvaluateToolsRequest{Calls: calls})
	if err != nil || len(response.GetEvaluations()) != len(calls) {
		t.Fatal(response, err)
	}
	for i, e := range response.GetEvaluations() {
		if i < 5 && (e.GetErrorCode() != "TOOL_ARGUMENTS_INVALID" || e.GetDecision() != deny) || i == 5 && e.GetErrorCode() != "TOOL_NOT_FOUND" || i == 6 && e.GetDecision() != allow {
			t.Fatalf("第 %d 项 %v", i, e)
		}
	}
	req := &toolsv1.CallToolRequest{Call: call("demo_read")}
	req.Call.RawArguments = "{\"n\":9007199254740993}"
	result, err := client.CallTool(t.Context(), req)
	if err != nil || result.GetResult().GetContent()[0].GetText().GetText() != "demo_read "+req.Call.RawArguments {
		t.Fatal(result, err)
	}
}
