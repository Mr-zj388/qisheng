package integration_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/pkg/knownurl"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v4"
)

func startSearch(t *testing.T, endpoint string) *webCaller {
	t.Helper()
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "egress", "tools", "web", "exa", "server"}}
	if endpoint != "" {
		var cfg yaml.Node
		if err := cfg.Encode(map[string]string{"endpoint": endpoint}); err != nil {
			t.Fatal(err)
		}
		opts.ProfileConfig = map[string]yaml.Node{"exa": cfg}
	}
	c := &webCaller{}
	if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), plugintest.NewSecrets(), egress.New("0.0.0"), plugintest.WithHelper("tools", nil), plugintest.WithHelper("web", nil), plugintest.WithHelper("exa", nil), c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestExaLive(t *testing.T) {
	if os.Getenv("QISHENG_EXA_LIVE") != "1" {
		t.Skip("仅手动验证默认出网策略与 Exa 免密钥搜索")
	}
	c := startSearch(t, "")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	res, err := c.CallTool(ctx, &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "live", Name: "web_search", RawArguments: `{"query":"Go programming language official documentation"}`}})
	if err != nil {
		t.Fatal(err)
	}
	text := resultText(t, res.GetResult())
	if res.GetResult().GetIsError() {
		t.Fatal(text)
	}
	if !strings.Contains(text, "https://") {
		t.Fatal("免密钥搜索没有返回网页链接")
	}
	t.Logf("默认出网策略免密钥搜索成功，返回 %d 字节", len(text))
}

func TestWebSearchAndFetch(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("观星记录")) }))
	defer page.Close()
	links := []string{page.URL + "/guide?night=1", page.URL + "/wiki/O'Reilly_Media", page.URL + "/wiki/Go_(programming_language)", page.URL + "/foo)"}
	server := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	type input struct {
		Query string `json:"query"`
	}
	mcp.AddTool(server, &mcp.Tool{Name: "web_search_exa"}, func(ctx context.Context, req *mcp.CallToolRequest, args input) (*mcp.CallToolResult, any, error) {
		if args.Query == "限额" {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "API key required: rate limit, secret"}}}, nil, nil
		}
		var results []mcp.Content
		for _, link := range links {
			results = append(results, &mcp.TextContent{Text: "Title: 观星\nURL: " + link + "\nHighlights: 详情"})
		}
		return &mcp.CallToolResult{Content: results}, nil, nil
	})
	upstream := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(upstream.Close)
	c := startSearch(t, upstream.URL)
	req := &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "search1", Name: "web_search", RawArguments: `{"query":"观星"}`}}
	result, err := c.CallTool(t.Context(), req)
	if err != nil || result.GetResult().GetIsError() {
		t.Fatal(result, err)
	}
	text := resultText(t, result.GetResult())
	known := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.ToolResult, Text: text, Completed: true, Committed: true}})
	for _, link := range links {
		if !strings.Contains(text, "观星\n"+link+"\n详情") {
			t.Fatal(text)
		}
		fetch := fetchRequest(link)
		fetch.Context.KnownUrls = known
		result, err = c.CallTool(t.Context(), fetch)
		if err != nil || result.GetResult().GetIsError() || resultText(t, result.GetResult()) != "观星记录" {
			t.Errorf("完整地址未放行 %s，%v，%v", link, result, err)
		}
	}
	for _, path := range []string{"/wiki/O", "/foo", "/wiki/Go_(programming_language"} {
		fetch := fetchRequest(page.URL + path)
		fetch.Context.KnownUrls = known
		result, err = c.CallTool(t.Context(), fetch)
		if err != nil || result.GetEvaluation().GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY || !result.GetResult().GetIsError() {
			t.Errorf("截断地址应被拒绝 %s，%v，%v", path, result, err)
		}
	}
	req.Call.RawArguments = `{"query":"限额"}`
	result, err = c.CallTool(t.Context(), req)
	if err != nil || !result.GetResult().GetIsError() || !strings.Contains(resultText(t, result.GetResult()), "额度受限") || strings.Contains(result.String(), "secret") {
		t.Fatal(result, err)
	}
}
