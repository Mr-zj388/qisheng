package integration_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/pkg/knownurl"
	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

type webCaller struct {
	sdk.Host
	toolsv1.ToolServiceClient
	toolsv1.ApprovalRuleServiceClient
}

func (c *webCaller) user(t *testing.T) context.Context {
	return c.WithRequester(t.Context(), &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER})
}

func (*webCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "server", Version: "0.0.0", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: toolsv1.ToolService_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ApprovalRuleService_ServiceDesc.ServiceName},
		}}
}

func (c *webCaller) Start(_ context.Context, host sdk.Host) error {
	c.Host = host
	conn, err := host.Dependency(toolsv1.ToolService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.ToolServiceClient = toolsv1.NewToolServiceClient(conn)
	conn, err = host.Dependency(toolsv1.ApprovalRuleService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.ApprovalRuleServiceClient = toolsv1.NewApprovalRuleServiceClient(conn)
	return nil
}

func startWeb(t *testing.T) *webCaller {
	t.Helper()
	c := &webCaller{}
	opts := plugintest.Options{CriticalPluginIDs: []string{"storage", "egress", "tools", "web", "server"}}
	if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), plugintest.NewEgress(), plugintest.WithHelper("tools", nil), plugintest.WithHelper("web", nil), c); err != nil {
		t.Fatal(err)
	}
	return c
}

func fetchRequest(target string) *toolsv1.CallToolRequest {
	args, _ := json.Marshal(map[string]string{"url": target})
	return &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "fetch1", Name: "web_fetch", RawArguments: string(args)}, Context: &toolsv1.ApprovalContext{
		KnownUrls: knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.User, Text: target, Completed: true, Committed: true}}),
	}}
}

func resultText(t *testing.T, result *commonv1.ToolResultItem) string {
	t.Helper()
	if len(result.GetContent()) != 1 {
		t.Fatalf("期望一份工具结果，得到 %v", result)
	}
	return result.GetContent()[0].GetText().GetText()
}

func TestWebFetchChineseURLBoundaries(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer site.Close()
	c := startWeb(t)
	for _, tc := range []struct {
		text  string
		paths []string
	}{
		{site.URL + "/article，请总结。", []string{"/article"}},
		{site.URL + "/a，" + site.URL + "/b", []string{"/a", "/b"}},
	} {
		known := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.User, Text: tc.text, Completed: true, Committed: true}})
		for _, path := range tc.paths {
			req := fetchRequest(site.URL + path)
			req.Context.KnownUrls = known
			res, err := c.CallTool(t.Context(), req)
			if err != nil || res.GetResult().GetIsError() || resultText(t, res.GetResult()) != path {
				t.Errorf("无人值守未放行 %s，%v，%v", path, res, err)
			}
		}
		req := fetchRequest(tc.text)
		req.Context.KnownUrls = known
		res, err := c.CallTool(t.Context(), req)
		if err != nil || res.GetEvaluation().GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY || !res.GetResult().GetIsError() {
			t.Errorf("无人值守应拒绝整句 %s，%v，%v", tc.text, res, err)
		}
	}
}

func TestWebFetchQuotedApostrophe(t *testing.T) {
	const path = "/wiki/O'Reilly_Media"
	var prefixHits atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/wiki/O" {
			prefixHits.Add(1)
		}
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer site.Close()
	c := startWeb(t)
	for _, suffix := range []string{"看看", ",", "和", ")"} {
		text := "请打开'" + site.URL + path + "'" + suffix
		known := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.User, Text: text, Completed: true, Committed: true}})
		req := fetchRequest(site.URL + path)
		req.Context.KnownUrls = known
		res, err := c.CallTool(t.Context(), req)
		if err != nil || res.GetResult().GetIsError() || resultText(t, res.GetResult()) != path {
			t.Errorf("%s 未放行完整网址，%v", text, err)
		}
		req = fetchRequest(site.URL + "/wiki/O")
		req.Context.KnownUrls = known
		res, err = c.CallTool(t.Context(), req)
		if err != nil || res.GetEvaluation().GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY || prefixHits.Load() != 0 {
			t.Errorf("%s 应拒绝截断前缀，实际访问 %d 次，%v", text, prefixHits.Load(), err)
		}
	}
}

func TestWebFetch(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<title>观星指南</title><nav>首页</nav><article><h2>注意事项</h2><p>夜间观测需要准备好手电筒与记录本，出发前记得查看天气预报。</p></article>"))
	}))
	defer site.Close()
	c := startWeb(t)
	res, err := c.CallTool(t.Context(), fetchRequest(site.URL))
	if err != nil || res.GetResult().GetIsError() {
		t.Fatal(res, err)
	}
	text := resultText(t, res.GetResult())
	if !strings.Contains(text, "观星指南") || !strings.Contains(text, "## 注意事项") || strings.Contains(text, "首页") {
		t.Fatal(text)
	}
}

func TestWebFetchContent(t *testing.T) {
	const limit = 5 << 20
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	if _, err := writer.Write([]byte("<!--" + strings.Repeat("x", limit) + "--><p>不能绕过上限</p>")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("原文\n"))
		case "/md":
			w.Header().Set("Content-Type", "text/markdown")
			_, _ = w.Write([]byte("## 标题\n"))
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":"value"}`))
		case "/binary":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0, 1, 2})
		case "/png":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n<p>伪装的图片</p>"))
		case "/pdf":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("%PDF-1.7\n伪装成文本"))
		case "/gzip", "/decoded":
			w.Header().Set("Content-Type", "text/html")
			if r.URL.Path == "/decoded" {
				w.Header().Set("Content-Encoding", "gzip")
			}
			_, _ = w.Write(zipped.Bytes())
		case "/large":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(strings.Repeat("a", limit+1)))
		case "/html-large", "/xhtml-large":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if r.URL.Path == "/xhtml-large" {
				w.Header().Set("Content-Type", "application/xhtml+xml")
			}
			_, _ = w.Write([]byte(strings.Repeat(" ", 2<<20) + "<p>超过抽取上限</p>"))
		case "/error":
			http.Error(w, "不回显响应", http.StatusServiceUnavailable)
		}
	}))
	defer site.Close()
	c := startWeb(t)
	for _, tc := range []struct {
		path, want string
		failed     bool
	}{
		{"/text", "原文\n", false}, {"/md", "## 标题\n", false}, {"/json", `{"key":"value"}`, false},
		{"/binary", "二进制", true}, {"/large", "5 MiB", true}, {"/error", "503", true},
		{"/png", "二进制", true}, {"/pdf", "二进制", true}, {"/gzip", "二进制", true}, {"/decoded", "5 MiB", true},
		{"/html-large", "2 MiB", true}, {"/xhtml-large", "2 MiB", true},
	} {
		res, err := c.CallTool(t.Context(), fetchRequest(site.URL+tc.path))
		if err != nil {
			t.Fatal(err)
		}
		got := resultText(t, res.GetResult())
		if res.GetResult().GetIsError() != tc.failed || (!tc.failed && got != tc.want) || !strings.Contains(got, tc.want) || strings.Contains(got, "不回显响应") {
			t.Errorf("%s 未正确处理，返回 %.100s", tc.path, got)
		}
	}
}

func TestWebFetchAtLimit(t *testing.T) {
	body := strings.Repeat("字", (5<<20)/3) + "ab"
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(body))
	}))
	defer site.Close()
	c := startWeb(t)
	res, err := c.CallTool(t.Context(), fetchRequest(site.URL))
	if err != nil || res.GetSpill().GetSizeBytes() != 5<<20 {
		t.Fatalf("5 MiB 响应未正确传递 %v，%v", res.GetSpill(), err)
	}
}

func TestWebRedirects(t *testing.T) {
	var hits atomic.Int32
	end := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if len(r.Header.Values("Referer")) != 0 {
			t.Error("跨源重定向泄漏了前跳网址")
		}
		_, _ = w.Write([]byte("最终正文"))
	}))
	defer end.Close()
	middle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, end.URL+"/private?second=2", http.StatusFound)
	}))
	defer middle.Close()
	hop := strings.Replace(middle.URL, "127.0.0.1", "localhost", 1)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if n > 0 {
			http.Redirect(w, r, "/"+strconv.Itoa(n-1), http.StatusFound)
			return
		}
		http.Redirect(w, r, hop+"/private?first=1", http.StatusFound)
	}))
	defer site.Close()
	c := startWeb(t)
	req := fetchRequest(site.URL + "/3")
	for _, origin := range []string{hop, end.URL} {
		for _, interactive := range []bool{false, true} {
			ctx := t.Context()
			if interactive {
				ctx = c.user(t)
			}
			res, err := c.CallTool(ctx, req)
			e := res.GetEvaluation()
			if err != nil || strings.Contains(res.String(), "private") || e.GetDestinationOrigin() != origin || hits.Load() != 0 {
				t.Fatalf("未拦截或泄漏了跳转地址 %v，%v", res, err)
			}
			if !interactive {
				if e.GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY || !res.GetResult().GetIsError() {
					t.Fatal(res)
				}
				continue
			}
			if e.GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL || res.GetResult() != nil || e.GetApprovalFingerprint() == "" {
				t.Fatal(res)
			}
			req.Call.ApprovedFingerprints = append(req.Call.ApprovedFingerprints, e.GetApprovalFingerprint())
		}
		// 无人值守不能使用交互审批指纹。下一跳自动化测试通过已知地址放行本跳。
		if origin == hop {
			req.Context.KnownUrls = append(req.Context.KnownUrls, hop+"/private?first=1")
		}
	}
	req.Context.KnownUrls = req.Context.KnownUrls[:1]
	res, err := c.CallTool(c.user(t), req)
	if err != nil || resultText(t, res.GetResult()) != "最终正文" || hits.Load() != 1 {
		t.Fatal(res, err)
	}
	req = fetchRequest(site.URL + "/4")
	req.Context.KnownUrls = append(req.Context.KnownUrls, hop+"/private?first=1", end.URL+"/private?second=2")
	res, err = c.CallTool(t.Context(), req)
	if err != nil || !res.GetResult().GetIsError() || !strings.Contains(resultText(t, res.GetResult()), "5") || strings.Contains(res.String(), "private") || hits.Load() != 1 {
		t.Fatal(res, err)
	}
}

func TestWebRedirectInvalidUTF8(t *testing.T) {
	var hits atomic.Int32
	end := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer end.Close()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			w.Header().Set("Location", "/private?q=\xff")
		case "/cross":
			w.Header().Set("Location", end.URL+"/private?q=\xff")
		default:
			hits.Add(1)
			return
		}
		w.WriteHeader(http.StatusFound)
	}))
	defer site.Close()
	c := startWeb(t)
	for _, path := range []string{"/same", "/cross"} {
		res, err := c.CallTool(c.user(t), fetchRequest(site.URL+path))
		if err != nil || !res.GetResult().GetIsError() || strings.Contains(res.String(), "private") || hits.Load() != 0 {
			t.Errorf("%s 应在请求前返回脱敏工具错误，得到 %v，%v，访问次数 %d", path, res, err, hits.Load())
		}
	}
}

func TestWebFetchTimeout(t *testing.T) {
	t.Parallel()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer site.Close()
	c := startWeb(t)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	start := time.Now()
	res, err := c.CallTool(ctx, fetchRequest(site.URL))
	if err != nil || !res.GetResult().GetIsError() || !strings.Contains(resultText(t, res.GetResult()), "超时") || time.Since(start) < 29*time.Second {
		t.Fatalf("未按 30 秒超时处理 %v，%v", res, err)
	}
}

func TestWebDestinationRules(t *testing.T) {
	var hits atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); _, _ = w.Write([]byte("网址已获准")) }))
	defer site.Close()
	c := startWeb(t)
	user := c.user(t)
	target := site.URL + "/path?private=1"
	req := fetchRequest(target)
	var history []knownurl.Entry
	for _, source := range []knownurl.Source{knownurl.Answer, knownurl.Thinking, knownurl.ToolArguments, knownurl.Summary} {
		history = append(history, knownurl.Entry{Source: source, Text: target, Completed: true, Committed: true})
	}
	req.Context.KnownUrls = knownurl.Extract(nil, history)
	_, err := c.CreateApprovalRule(user, &toolsv1.CreateApprovalRuleRequest{Scope: toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_TOOL, Target: "web_fetch", ToolSource: &toolsv1.ToolSource{ProviderId: "web", OriginalName: "web_fetch"}})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := c.CallTool(user, req)
	if err != nil || pending.GetEvaluation().GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL || pending.GetEvaluation().GetDestinationOrigin() != site.URL || strings.Contains(pending.String(), "private") {
		t.Fatal(pending, err)
	}
	for range 2 {
		blocked, err := c.CallTool(t.Context(), req)
		if err != nil || !blocked.GetResult().GetIsError() || strings.Contains(blocked.String(), "private") || hits.Load() != 0 {
			t.Fatal(blocked, err)
		}
		req.Context.KnownUrls = knownurl.Extract(req.Context.KnownUrls, []knownurl.Entry{{Source: knownurl.ToolResult, Text: resultText(t, blocked.GetResult()), Completed: true, Committed: true, IsError: blocked.GetResult().GetIsError()}})
	}
	_, err = c.CreateApprovalRule(user, &toolsv1.CreateApprovalRuleRequest{Scope: toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_DOMAIN, Target: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	allowed, err := c.CallTool(t.Context(), req)
	if err != nil || resultText(t, allowed.GetResult()) != "网址已获准" || hits.Load() != 1 {
		t.Fatal(allowed, err)
	}
}

func TestWebSearchProviderUnavailable(t *testing.T) {
	c := startWeb(t)
	req := &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "search1", Name: "web_search"}}
	for _, args := range []string{`{}`, `{"query":"   "}`, `{"query":"abc","unexpected":1}`} {
		req.Call.RawArguments = args
		res, err := c.CallTool(t.Context(), req)
		if err != nil || res.GetEvaluation().GetErrorCode() != "TOOL_ARGUMENTS_INVALID" {
			t.Fatal(res, err)
		}
	}
	req.Call.RawArguments = `{"query":"观测方法"}`
	res, err := c.CallTool(t.Context(), req)
	if err != nil || !res.GetResult().GetIsError() || !strings.Contains(resultText(t, res.GetResult()), "提供方") {
		t.Fatal(res, err)
	}
}

func TestWebRedirectScheme(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://"+r.Host+"/private", http.StatusFound)
	}))
	defer site.Close()
	c := startWeb(t)
	res, err := c.CallTool(c.user(t), fetchRequest(site.URL))
	if err != nil || res.GetEvaluation().GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL || strings.Contains(res.String(), "private") {
		t.Fatal(res, err)
	}
}
