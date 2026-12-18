package tools_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/pkg/knownurl"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
)

const secretURL = "https://example.test/read?key=never-echo"

func web() *provider {
	fetch := definition("web_fetch")
	fetch.DestinationParameter = "url"
	return static("web", fetch)
}

func fetch(url string) *toolsv1.ToolCall {
	c := call("web_fetch")
	c.RawArguments = "{\"url\":" + strconv.Quote(url) + "}"
	return c
}

func TestUnknownDestinationModes(t *testing.T) {
	client := start(t, t.TempDir(), web())
	user := client.user(t)
	for _, tc := range []struct {
		mode                    commonv1.ApprovalMode
		interactive, unattended toolsv1.ApprovalDecision
	}{
		{ask, wait, deny},
		{assisted, wait, deny},
		{full, allow, allow},
	} {
		req := &toolsv1.CallToolRequest{Context: &toolsv1.ApprovalContext{Mode: tc.mode}, Call: fetch(secretURL)}
		interactive, err := client.CallTool(user, req)
		if err != nil || interactive.GetEvaluation().GetDecision() != tc.interactive {
			t.Fatalf("%v 交互判定 %v，%v", tc.mode, interactive, err)
		}
		unattended, err := client.CallTool(t.Context(), req)
		if err != nil || unattended.GetEvaluation().GetDecision() != tc.unattended {
			t.Fatalf("%v 无人值守判定 %v，%v", tc.mode, unattended, err)
		}
		if tc.mode == full && (interactive.GetResult() == nil || unattended.GetResult() == nil || interactive.GetResult().GetIsError() || unattended.GetResult().GetIsError()) {
			t.Fatal("完全访问未执行工具")
		}
	}
}

func TestKnownDestinations(t *testing.T) {
	client := start(t, t.TempDir(), web())
	user := client.user(t)
	poisoned := knownurl.Extract(nil, []knownurl.Entry{
		{Source: knownurl.User, Text: secretURL + "-more", Completed: true, Committed: true},
		{Source: knownurl.Answer, Text: secretURL, Completed: true, Committed: true},
		{Source: knownurl.Summary, Text: secretURL, Completed: true, Committed: true},
	})
	for _, mode := range []commonv1.ApprovalMode{ask, assisted} {
		req := &toolsv1.CallToolRequest{Context: &toolsv1.ApprovalContext{Mode: mode, KnownUrls: poisoned}, Call: fetch(secretURL)}
		pending, err := client.CallTool(user, req)
		if err != nil || pending.GetEvaluation().GetDecision() != wait || pending.GetEvaluation().GetDestinationOrigin() != "https://example.test" || strings.Contains(pending.String(), "never-echo") {
			t.Fatalf("交互审批 %v，%v", pending, err)
		}
		req.Call.ApprovedFingerprints = []string{pending.GetEvaluation().GetApprovalFingerprint()}
		result, err := client.CallTool(user, req)
		if err != nil || result.GetEvaluation().GetDecision() != allow {
			t.Fatalf("批准一次 %v，%v", result, err)
		}
		for _, url := range []string{secretURL, secretURL + "2"} {
			req.Call.RawArguments = fetch(url).GetRawArguments()
			blocked, err := client.CallTool(t.Context(), req)
			if err != nil || blocked.GetEvaluation().GetDecision() != deny || !blocked.GetResult().GetIsError() || strings.Contains(blocked.String(), "never-echo") {
				t.Fatalf("自动化拒绝 %v，%v", blocked, err)
			}
			req.Context.KnownUrls = knownurl.Extract(req.GetContext().GetKnownUrls(), []knownurl.Entry{{Source: knownurl.ToolResult, Text: blocked.GetResult().GetContent()[0].GetText().GetText(), Completed: true, Committed: true, IsError: blocked.GetResult().GetIsError()}})
		}
		changed, err := client.CallTool(user, req)
		if err != nil || changed.GetEvaluation().GetDecision() != wait {
			t.Fatalf("不同参数不能复用批准 %v，%v", changed, err)
		}
	}
	for _, source := range []knownurl.Source{knownurl.User, knownurl.ToolResult} {
		run := &toolsv1.ApprovalContext{KnownUrls: knownurl.Extract(nil, []knownurl.Entry{{Source: source, Text: secretURL + "#section", Completed: true, Committed: true}})}
		response, err := client.EvaluateTools(t.Context(), &toolsv1.EvaluateToolsRequest{Context: run, Calls: []*toolsv1.ToolCall{fetch(secretURL + "#other"), fetch(secretURL + "&data=x"), fetch("file:///secret"), fetch("https://example.test/read")}})
		if err != nil || len(response.GetEvaluations()) != 4 {
			t.Fatal(response, err)
		}
		for i, want := range []toolsv1.ApprovalDecision{allow, deny, deny, deny} {
			if response.GetEvaluations()[i].GetDecision() != want {
				t.Fatalf("压缩前来源 %v 第 %d 项 %v", source, i, response)
			}
		}
	}
}

func TestRedirectApproval(t *testing.T) {
	p := web()
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		for _, target := range []string{"https://known.test/next", secretURL} {
			if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Destination{Destination: target}}); err != nil {
				return err
			}
			ack, err := stream.Recv()
			if err != nil {
				return err
			}
			if !ack.GetDestinationAllowed() {
				return errors.New("未确认跳转")
			}
		}
		return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: "最终正文"}})
	}
	client := start(t, t.TempDir(), p)
	user := client.user(t)
	req := &toolsv1.CallToolRequest{Call: fetch("https://start.test"), Context: &toolsv1.ApprovalContext{KnownUrls: []string{"https://start.test", "https://known.test/next"}}}
	pending, err := client.CallTool(user, req)
	if err != nil || pending.GetEvaluation().GetDecision() != wait || pending.GetEvaluation().GetDestinationOrigin() != "https://example.test" || strings.Contains(pending.String(), "never-echo") {
		t.Fatal(pending, err)
	}
	req.Call.ApprovedFingerprints = []string{pending.GetEvaluation().GetApprovalFingerprint()}
	blocked, err := client.CallTool(t.Context(), req)
	if err != nil || blocked.GetEvaluation().GetDecision() != deny || strings.Contains(blocked.String(), "never-echo") {
		t.Fatal(blocked, err)
	}
	result, err := client.CallTool(user, req)
	if err != nil || result.GetEvaluation().GetDecision() != allow || result.GetResult().GetContent()[0].GetText().GetText() != "最终正文" {
		t.Fatal(result, err)
	}
}

func TestUndeclaredRedirect(t *testing.T) {
	p := actions()
	p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, _ *toolsv1.Execution) error {
		return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Destination{Destination: secretURL}})
	}
	client := start(t, t.TempDir(), p)
	_, err := client.CallTool(client.user(t), &toolsv1.CallToolRequest{Call: call("demo_read")})
	if err == nil || strings.Contains(err.Error(), "never-echo") {
		t.Fatalf("未声明目的地的工具不得请求跳转 %v", err)
	}
}
