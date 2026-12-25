package tools_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"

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
	return &toolsv1.ToolCall{CallId: uuid.NewString(), Name: name, RawArguments: "{}"}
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

func TestCallIDs(t *testing.T) {
	client := start(t, t.TempDir(), actions())
	user := client.user(t)
	for _, id := range []string{"", " \t"} {
		c := call("demo_danger")
		c.CallId = id
		if _, err := client.EvaluateTools(user, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{c}}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("评估未拒绝空调用 ID，得到 %v", err)
		}
		if _, err := client.CallTool(user, &toolsv1.CallToolRequest{Call: c, Context: &toolsv1.ApprovalContext{Mode: full}}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("派发未拒绝空调用 ID，得到 %v", err)
		}
	}
	first, second := call("demo_danger"), call("demo_danger")
	second.CallId = first.CallId
	if _, err := client.EvaluateTools(user, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{first, second}}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("批内重复调用 ID 应被拒绝，得到 %v", err)
	}
	second.CallId = "other-call"
	batch, err := client.EvaluateTools(user, &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{first, second}})
	if err != nil || len(batch.GetEvaluations()) != 2 {
		t.Fatal(batch, err)
	}
	second.ApprovedFingerprints = []string{batch.GetEvaluations()[0].GetApprovalFingerprint()}
	response, err := client.CallTool(user, &toolsv1.CallToolRequest{Call: second})
	if err != nil || response.GetEvaluation().GetDecision() != wait {
		t.Fatal("不可在另一调用复用指纹", response, err)
	}
}

func TestExactNumericConstraints(t *testing.T) {
	d := definition("demo_numbers")
	schema, err := structpb.NewStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			"max":      map[string]any{"maximum": 9007199254740992},
			"min":      map[string]any{"minimum": -9007199254740992},
			"below":    map[string]any{"exclusiveMaximum": 9007199254740992},
			"above":    map[string]any{"exclusiveMinimum": 9007199254740992},
			"even":     map[string]any{"multipleOf": 2},
			"fraction": map[string]any{"multipleOf": 0.1},
			"items":    map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.InputSchema = schema
	client := start(t, t.TempDir(), static("demo", d))
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		// 未约束的属性也必须在参数解码时限制数值规模。
		{`{"n":1e1000000}`, false},
		{`{"n":1e-1000000}`, false},
		{`{"n":` + strings.Repeat("9", 129) + `}`, false},
		{`{"n":-2.5E+3,"items":[9007199254740993]}`, true},
		{`{"max":9007199254740993}`, false},
		{`{"min":-9007199254740993}`, false},
		{`{"even":9007199254740993}`, false},
		{`{"fraction":0.30000000000000001}`, false},
		{`{"items":[9007199254740992.1]}`, false},
		{`{"items":[1e-333]}`, false},
		{`{"max":9007199254740992,"min":-9007199254740992,"even":9007199254740994}`, true},
		{`{"below":9007199254740991.9,"above":9007199254740993}`, true},
		{`{"fraction":0.3,"items":[9007199254740993,1.2e2]}`, true},
	} {
		c := call("demo_numbers")
		c.RawArguments = tc.raw
		req := &toolsv1.EvaluateToolsRequest{Calls: []*toolsv1.ToolCall{c}}
		batch, err := client.EvaluateTools(t.Context(), req)
		if err != nil || len(batch.GetEvaluations()) != 1 {
			t.Fatal(batch, err)
		}
		response, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: c})
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range []*toolsv1.ToolEvaluation{batch.GetEvaluations()[0], response.GetEvaluation()} {
			if tc.valid && e.GetDecision() != allow || !tc.valid && (e.GetDecision() != deny || e.GetErrorCode() != "TOOL_ARGUMENTS_INVALID") {
				t.Errorf("%s 判定错误 %v", tc.raw, e)
			}
		}
		if response.GetResult().GetIsError() == tc.valid {
			t.Errorf("%s 执行结果错误 %v", tc.raw, response.GetResult())
		}
	}
}

func TestCallToolChecksScheduledDefinition(t *testing.T) {
	client := start(t, t.TempDir(), actions())
	user := client.user(t)
	for _, field := range []string{"source", "concurrency", "risk"} {
		t.Run(field, func(t *testing.T) {
			call := call("demo_read")
			run := &toolsv1.ApprovalContext{Mode: full}
			batch, err := client.EvaluateTools(user, &toolsv1.EvaluateToolsRequest{Context: run, Calls: []*toolsv1.ToolCall{call}})
			if err != nil {
				t.Fatal(err)
			}
			expected := batch.Evaluations[0]
			switch field {
			case "source":
				expected.ToolSource.OriginalName = "previous"
			case "concurrency":
				expected.ConcurrencySafe = true
			case "risk":
				expected.RiskLevel = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE
			}
			req := &toolsv1.CallToolRequest{Context: run, Call: call, Expected: expected}
			result, err := client.CallTool(user, req)
			if err != nil || result.GetEvaluation().GetDecision() != wait || result.GetResult() != nil {
				t.Fatalf("旧评估被放行 %v %v", result, err)
			}
			result, err = client.CallTool(t.Context(), req)
			if err != nil || result.GetEvaluation().GetDecision() != deny || !result.GetResult().GetIsError() {
				t.Fatalf("无人值守时未拒绝过期评估 %v %v", result, err)
			}
		})
	}
}
