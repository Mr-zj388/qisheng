package tools_test

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	t.Run("设置与撤销", func(t *testing.T) {
		client := start(t, dir, actions(), mcp(invalidPatternTool(), external("good")))
		providers, err := client.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
		if err != nil || len(providers) != 1 {
			t.Fatalf("未发现设置接口 %v，%v", providers, err)
		}
		handler := httpx.RouteHandler(serverv1.NewRouteProviderClient(providers[0].Conn), client.Logger())
		request := func(ctx context.Context, method, path, body string, status int, want string) {
			t.Helper()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, method, "/api/tools"+path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			handler.ServeHTTP(rec, req)
			if rec.Code != status || !strings.Contains(rec.Body.String(), want) {
				t.Fatalf("%s %s 返回 %d，%s", method, path, rec.Code, rec.Body.String())
			}
		}
		user := client.user(t)
		request(t.Context(), "GET", "/settings", "", 403, "FORBIDDEN")
		request(user, "GET", "", "", 200, "current_time")
		request(user, "GET", "", "", 200, "mcp__my_server__good")
		request(user, "GET", "/settings", "", 200, "APPROVAL_MODE_REQUEST")
		request(user, "PUT", "/settings", "{}", 422, "APPROVAL_MODE_INVALID")
		request(user, "PUT", "/settings", "{\"mode\":999}", 422, "APPROVAL_MODE_INVALID")
		request(user, "PUT", "/settings", "{\"mode\":\"APPROVAL_MODE_ASSISTED\"}", 200, "")
		rule, err := client.CreateApprovalRule(user, &toolsv1.CreateApprovalRuleRequest{Scope: domain, Target: "localhost"})
		if err != nil {
			t.Fatal(err)
		}
		request(user, "GET", "/approval-rules", "", 200, "localhost")
		path := "/approval-rules/" + rule.GetRule().GetId()
		request(user, "DELETE", path, "", 200, "")
		request(user, "DELETE", path, "", 404, "APPROVAL_RULE_NOT_FOUND")
	})
	t.Run("重启后默认审批模式生效", func(t *testing.T) {
		client := start(t, dir, actions())
		settings, err := client.GetDefaultApprovalMode(t.Context(), &toolsv1.GetDefaultApprovalModeRequest{})
		if err != nil || settings.GetMode() != assisted {
			t.Fatal(settings, err)
		}
		result, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: call("demo_write")})
		if err != nil || result.GetEvaluation().GetDecision() != allow {
			t.Fatal(result, err)
		}
	})
}
