package exa_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/exa"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	webv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/web/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"go.yaml.in/yaml/v4"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"exa": func(json.RawMessage) (sdk.Plugin, error) { return exa.New("0.0.0"), nil },
	})
}

type caller struct {
	sdk.Host
	webv1.WebSearchProviderClient
}

func (*caller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "server", Version: "0.0.0", Permissions: &kernelv1.Permissions{SetRequester: true}, Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: webv1.WebSearchProvider_ServiceDesc.ServiceName},
		{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
	}}
}

func (c *caller) Start(_ context.Context, host sdk.Host) error { c.Host = host; return nil }

func start(t *testing.T, endpoint string) *caller {
	t.Helper()
	return startWithStorage(t, endpoint, t.TempDir())
}

func launchWithStorage(t *testing.T, endpoint, dir string) (*caller, func() error) {
	t.Helper()
	var cfg yaml.Node
	if err := cfg.Encode(map[string]string{"endpoint": endpoint}); err != nil {
		t.Fatal(err)
	}
	opts := plugintest.Options{CriticalPluginIDs: []string{"server", "exa", "egress", "secrets"}, ProfileConfig: map[string]yaml.Node{"exa": cfg}}
	c := &caller{}
	stop, err := plugintest.Launch(t, opts, plugintest.NewStorage(dir), plugintest.NewEgress(), plugintest.NewSecrets(), plugintest.WithHelper("exa", nil), c)
	if err != nil {
		t.Fatal(err)
	}
	providers, err := c.Providers(webv1.WebSearchProvider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 {
		_ = stop()
		t.Fatal(providers, err)
	}
	c.WebSearchProviderClient = webv1.NewWebSearchProviderClient(providers[0].Conn)
	return c, stop
}

func startWithStorage(t *testing.T, endpoint, dir string) *caller {
	t.Helper()
	c, stop := launchWithStorage(t, endpoint, dir)
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("清理测试内核: %v", err)
		}
	})
	return c
}

type fakeMCP struct {
	t                        *testing.T
	properties               map[string]any
	handshakes, lists, calls atomic.Int32
	rejectMethod             string
	reject                   func(http.ResponseWriter, int)
	call                     func(http.ResponseWriter, *http.Request, map[string]any) string
}

func (s *fakeMCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var req struct {
		ID     int
		Method string
		Params struct {
			Name      string
			Arguments map[string]any
		}
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.t.Error(err)
		return
	}
	if req.Method == s.rejectMethod {
		s.reject(w, req.ID)
		return
	}
	var result any
	switch req.Method {
	case "initialize":
		s.handshakes.Add(1)
		w.Header().Set("Mcp-Session-Id", "session")
		result = map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "fake", "version": "1"}}
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
		return
	case "tools/list":
		s.lists.Add(1)
		result = map[string]any{"tools": []any{map[string]any{"name": "web_search_exa", "inputSchema": map[string]any{"type": "object", "properties": s.properties}}}}
	case "tools/call":
		s.calls.Add(1)
		if req.Params.Name != "web_search_exa" || r.Header.Get("Mcp-Session-Id") != "session" {
			s.t.Error("工具名或会话不正确")
		}
		text := s.call(w, r, req.Params.Arguments)
		if text == "" {
			return
		}
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}}
	default:
		s.t.Errorf("意外调用 %s", req.Method)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
}

func TestSearch(t *testing.T) {
	const query = "观星地点"
	fake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]string{"type": "string"}, "numResults": map[string]string{"type": "integer"}}}
	fake.call = func(_ http.ResponseWriter, r *http.Request, args map[string]any) string {
		if len(args) != 2 || args["query"] != query || args["numResults"] != float64(8) || r.Header.Get("x-api-key") != "" {
			t.Error("未按声明传参", args)
		}
		return "Title: 科普\nURL: https://example.com/guide\nHighlights: 观测\n第二行\n\nTitle: 日志\nPublished Date: 2026-01-01\nURL: https://example.com/log\nHighlights: 记录"
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	c := start(t, srv.URL)
	for range 2 {
		result, err := c.Search(t.Context(), &webv1.SearchRequest{Query: query})
		if err != nil || len(result.GetResults()) != 2 || result.Results[0].Title != "科普" || result.Results[0].Highlights != "观测\n第二行" || result.Results[1].Url != "https://example.com/log" || result.GetRawText() != "" {
			t.Fatal(result, err)
		}
	}
	if fake.handshakes.Load() != 1 || fake.lists.Load() != 1 || fake.calls.Load() != 2 {
		t.Fatal("未复用 MCP 会话与目录")
	}
}

func TestSearchObjectiveAndFallback(t *testing.T) {
	const original = "Title: 结果格式变更\nText: 原文保留"
	fake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]string{"type": "string"}, "objective": map[string]string{"type": "string"}}}
	fake.call = func(_ http.ResponseWriter, _ *http.Request, args map[string]any) string {
		if len(args) != 2 || args["objective"] != "查询" || args["query"] != "查询" {
			t.Error("未按目录传参", args)
		}
		return original
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	c := start(t, srv.URL)
	result, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "查询"})
	if err != nil || len(result.GetResults()) != 0 || result.GetRawText() != original {
		t.Fatal(result, err)
	}
}

func TestSearchAccessErrors(t *testing.T) {
	const direct = "Exa 免密钥访问需要直连，请把 mcp.exa.ai 加入出网例外列表，或配置 API Key"
	const limited = "Exa 免密钥额度受限，稍后再试或配置 API Key"
	for _, method := range []string{"tools/list", "tools/call"} {
		for _, tc := range []struct {
			name          string
			code          int
			message, want string
		}{
			{"HTTP 403", 403, "", direct},
			{"HTTP 429", 429, "", limited},
			{"RPC 限额", -32000, "Rate limit exceeded", limited},
			{"RPC 禁止", -32000, "403 Forbidden", direct},
			{"RPC 403", 403, "Access denied", direct},
			{"RPC 429", 429, "Too many requests", limited},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				var attempts atomic.Int32
				fake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}, rejectMethod: method}
				fake.reject = func(w http.ResponseWriter, id int) {
					attempts.Add(1)
					if tc.message == "" {
						http.Error(w, "secret", tc.code)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": tc.code, "message": tc.message + " secret", "data": "secret"}})
				}
				srv := httptest.NewServer(fake)
				t.Cleanup(srv.Close)
				c := start(t, srv.URL)
				_, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "secret"})
				if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "secret") || attempts.Load() != 1 || fake.handshakes.Load() != 1 {
					t.Errorf("期望脱敏且不重试，握手 %d，请求 %d，错误 %v", fake.handshakes.Load(), attempts.Load(), err)
				}
			})
		}
	}
}

func TestSearchReconnect(t *testing.T) {
	for _, recoverable := range []bool{true, false} {
		fake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}}
		fake.call = func(w http.ResponseWriter, r *http.Request, _ map[string]any) string {
			if fake.calls.Load() == 1 || !recoverable {
				panic(http.ErrAbortHandler)
			}
			return "重新连接成功"
		}
		srv := httptest.NewServer(fake)
		t.Cleanup(srv.Close)
		c := start(t, srv.URL)
		result, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "机密信息"})
		if recoverable && (err != nil || result.GetRawText() != "重新连接成功") {
			t.Errorf("未恢复 %v，%v", result, err)
		}
		if !recoverable && (err == nil || !strings.Contains(err.Error(), "断开") || strings.Contains(err.Error(), "机密信息")) {
			t.Errorf("持续断线 %v", err)
		}
		if fake.handshakes.Load() != 2 || fake.calls.Load() != 2 {
			t.Errorf("断线后应只重连一次，握手 %d，调用 %d", fake.handshakes.Load(), fake.calls.Load())
		}
	}
}

func (c *caller) user(t *testing.T) context.Context {
	return c.WithRequester(t.Context(), &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER})
}

func (c *caller) settings(t *testing.T) func(context.Context, string, string, int) string {
	t.Helper()
	routes, err := c.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(routes) != 1 {
		t.Fatalf("没有 Exa 设置接口 %v", err)
	}
	handler := httpx.RouteHandler(serverv1.NewRouteProviderClient(routes[0].Conn), c.Logger())
	return func(ctx context.Context, method, body string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(ctx, method, "/api/exa/settings", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(rec, r)
		if rec.Code != want || strings.Contains(rec.Body.String(), "sensitive") {
			t.Fatalf("设置响应错误或泄露密钥 HTTP %d", rec.Code)
		}
		return rec.Body.String()
	}
}

func TestSettings(t *testing.T) {
	fake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}}
	type search struct{ path, key string }
	requests := make(chan search, 1)
	fake.call = func(_ http.ResponseWriter, r *http.Request, _ map[string]any) string {
		requests <- search{r.URL.Path, r.Header.Get("x-api-key")}
		return "原文"
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	c := start(t, srv.URL)
	user, request := c.user(t), c.settings(t)
	request(t.Context(), "PUT", `{"apiKey":"sensitive"}`, 403)
	request(user, "PUT", `{"apiKey":"sensitive\n"}`, 422)
	for _, endpoint := range []string{"http://example.org", "http://localhost.example.org", "https://sensitive@host", "https://host/?key=sensitive", "https://host/#fragment", "file:///tmp"} {
		body := request(user, "PUT", `{"apiKey":"sensitive","endpoint":"`+endpoint+`"}`, 422)
		if !strings.Contains(body, "EXA_ENDPOINT_INVALID") {
			t.Fatal("缺少端点错误码")
		}
	}
	for _, tc := range []struct{ body, path, key string }{
		{`{}`, "/", ""},
		{`{"apiKey":"sensitive1"}`, "/", "sensitive1"},
		{`{"endpoint":"` + srv.URL + `/new"}`, "/new", "sensitive1"},
		{`{"apiKey":"sensitive2"}`, "/new", "sensitive2"},
		{`{"apiKey":"","endpoint":"` + srv.URL + `/other"}`, "/other", ""},
	} {
		saved := request(user, "PUT", tc.body, 200)
		settings := request(user, "GET", "", 200)
		for _, body := range []string{saved, settings} {
			var response struct {
				Data struct {
					Endpoint  string
					HasAPIKey bool
				}
			}
			if err := json.Unmarshal([]byte(body), &response); err != nil {
				t.Fatal(err)
			}
			if response.Data.Endpoint != srv.URL+strings.TrimSuffix(tc.path, "/") || response.Data.HasAPIKey != (tc.key != "") {
				t.Fatal("保存或读取返回的密钥状态或端点不符")
			}
		}
		if _, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "查询"}); err != nil {
			t.Fatal(err)
		}
		if <-requests != (search{tc.path, tc.key}) {
			t.Fatal("端点或密钥变更未应用到搜索请求")
		}
	}
	request(user, "PUT", `{"apiKey":"","endpoint":""}`, 200)
	if settings := request(user, "GET", "", 200); !strings.Contains(settings, "https://mcp.exa.ai/mcp") || strings.Contains(settings, `"hasApiKey":true`) {
		t.Fatal("未恢复免密钥默认端点")
	}
}

func TestEndpointAfterRestart(t *testing.T) {
	const configured = "https://configured.example/mcp"
	for _, tc := range []struct {
		name  string
		steps []string
		want  string
	}{
		{"沿用配置", nil, configured},
		{"只改密钥不覆盖配置", []string{`{"apiKey":"sensitive"}`}, configured},
		{"读取已保存端点", []string{`{"endpoint":"https://custom.example/mcp"}`}, "https://custom.example/mcp"},
		{"清空优先于配置", []string{`{"endpoint":"https://custom.example/mcp"}`, `{"endpoint":""}`}, "https://mcp.exa.ai/mcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if len(tc.steps) > 0 {
				c, stop := launchWithStorage(t, configured, dir)
				user, request := c.user(t), c.settings(t)
				for _, body := range tc.steps {
					request(user, "PUT", body, 200)
				}
				if err := stop(); err != nil {
					t.Fatal(err)
				}
			}
			c := startWithStorage(t, configured, dir)
			if !strings.Contains(c.settings(t)(c.user(t), "GET", "", 200), tc.want) {
				t.Fatalf("重启后未使用 %s", tc.want)
			}
		})
	}
}

func TestGetSettingsNotBlockedByConnecting(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	c := start(t, srv.URL)
	user, request := c.user(t), c.settings(t)

	searchCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	searchDone := make(chan error, 1)
	go func() {
		_, err := c.Search(searchCtx, &webv1.SearchRequest{Query: "查询"})
		searchDone <- err
	}()

	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("搜索未发起建连请求")
	}

	got := make(chan string, 1)
	go func() {
		got <- request(user, "GET", "", 200)
	}()

	select {
	case body := <-got:
		if !strings.Contains(body, srv.URL) {
			t.Fatalf("GET 返回端点不符: %s", body)
		}
	case <-time.After(time.Second):
		cancel()
		err := <-searchDone
		t.Fatalf("搜索建连阻塞了 GET /api/exa/settings: %v", err)
	}

	cancel()
	select {
	case err := <-searchDone:
		if err == nil {
			t.Fatal("取消挂起搜索后应返回错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("取消搜索后建连未退出")
	}
}

func TestConcurrentSettingsUpdateNeverLeaksNewKeyToOldEndpoint(t *testing.T) {
	var leaked atomic.Bool
	var hitsA, hitsB atomic.Int32
	newServer := func(forbiddenPrefix string, hits *atomic.Int32) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if strings.HasPrefix(r.Header.Get("x-api-key"), forbiddenPrefix) {
				leaked.Store(true)
			}
			// 让建连始终失败、不缓存旧会话，确保并发搜索持续走 (读端点 -> 读密钥 -> 建连) 路径。
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	srvA := newServer("sensitive-b-", &hitsA)
	srvB := newServer("sensitive-a-", &hitsB)

	c := start(t, srvA.URL)
	user, request := c.user(t), c.settings(t)
	request(user, "PUT", fmt.Sprintf(`{"endpoint":"%s/init","apiKey":"sensitive-a-0"}`, srvA.URL), http.StatusOK)

	routes, err := c.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(routes) != 1 {
		t.Fatalf("没有 Exa 设置接口 %v", err)
	}
	settingsHandler := httpx.RouteHandler(serverv1.NewRouteProviderClient(routes[0].Conn), c.Logger())

	for round := range 20 {
		nextURL, nextPrefix := srvB.URL, "sensitive-b-"
		if round%2 == 1 {
			nextURL, nextPrefix = srvA.URL, "sensitive-a-"
		}

		startGate := make(chan struct{})
		putDone := make(chan struct{})
		var wg sync.WaitGroup
		putStatus := make(chan int, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(putDone)
			<-startGate
			rec := httptest.NewRecorder()
			body := fmt.Sprintf(`{"endpoint":"%s/run/%d","apiKey":"%s%d"}`, nextURL, round, nextPrefix, round+1)
			r := httptest.NewRequestWithContext(user, http.MethodPut, "/api/exa/settings", strings.NewReader(body))
			r.Header.Set("Content-Type", "application/json")
			settingsHandler.ServeHTTP(rec, r)
			putStatus <- rec.Code
		}()
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-startGate
				for {
					_, _ = c.Search(t.Context(), &webv1.SearchRequest{Query: "查询"})
					select {
					case <-putDone:
						return
					default:
					}
				}
			}()
		}
		close(startGate)
		wg.Wait()

		if code := <-putStatus; code != http.StatusOK {
			t.Fatalf("第 %d 轮更新设置失败: HTTP %d", round, code)
		}
		if leaked.Load() {
			t.Fatalf("第 %d 轮并发切换端点与密钥时，新密钥被发往了旧端点", round)
		}
	}
	if hitsA.Load() == 0 || hitsB.Load() == 0 {
		t.Fatalf("并发建连未覆盖双端，A=%d B=%d", hitsA.Load(), hitsB.Load())
	}
}

func TestStaleGenerationSessionNotInstalled(t *testing.T) {
	oldDialPaused := make(chan struct{}, 1)
	releaseOldDial := make(chan struct{})
	var oldClosed, oldCalls atomic.Int32

	oldFake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}}
	oldFake.call = func(_ http.ResponseWriter, _ *http.Request, _ map[string]any) string {
		oldCalls.Add(1)
		return "旧端点结果"
	}
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			oldClosed.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// 仅在 tools/list 阶段暂停，使 initialize 已拿到会话 ID，便于观测后续 Close 发送的 DELETE。
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var peek struct{ Method string }
		_ = json.Unmarshal(raw, &peek)
		if peek.Method == "tools/list" {
			select {
			case oldDialPaused <- struct{}{}:
			default:
			}
			select {
			case <-releaseOldDial:
			case <-r.Context().Done():
				return
			}
		}
		reqClone := r.Clone(r.Context())
		reqClone.Body = io.NopCloser(strings.NewReader(string(raw)))
		oldFake.ServeHTTP(w, reqClone)
	}))
	t.Cleanup(func() {
		select {
		case <-releaseOldDial:
		default:
			close(releaseOldDial)
		}
		oldSrv.Close()
	})

	newFake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}}
	newFake.call = func(_ http.ResponseWriter, r *http.Request, _ map[string]any) string {
		if r.Header.Get("x-api-key") != "sensitive-new" {
			t.Error("新端点未收到新密钥")
		}
		return "新端点结果"
	}
	newSrv := httptest.NewServer(newFake)
	t.Cleanup(newSrv.Close)

	c := start(t, oldSrv.URL)
	user, request := c.user(t), c.settings(t)

	type searchResult struct {
		resp *webv1.SearchResponse
		err  error
	}
	firstDone := make(chan searchResult, 1)
	go func() {
		resp, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "查询"})
		firstDone <- searchResult{resp, err}
	}()

	select {
	case <-oldDialPaused:
	case <-time.After(5 * time.Second):
		t.Fatal("旧代次建连未进入 tools/list")
	}

	request(user, "PUT", fmt.Sprintf(`{"endpoint":"%s","apiKey":"sensitive-new"}`, newSrv.URL), http.StatusOK)
	close(releaseOldDial)

	select {
	case res := <-firstDone:
		if res.err != nil || res.resp.GetRawText() != "新端点结果" {
			t.Fatalf("配置变更后首次搜索未使用新配置: %v, %v", res.resp, res.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("等待首次搜索超时")
	}

	second, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "再次查询"})
	if err != nil || second.GetRawText() != "新端点结果" {
		t.Fatalf("后续搜索未使用新配置会话: %v, %v", second, err)
	}
	if oldClosed.Load() != 1 {
		t.Fatalf("旧代次连接应被关闭 1 次，实际 %d 次", oldClosed.Load())
	}
	if oldCalls.Load() != 0 {
		t.Fatalf("旧代次连接不应被安装或用于搜索，实际调用 %d 次", oldCalls.Load())
	}
	if newFake.handshakes.Load() != 1 || newFake.calls.Load() != 2 {
		t.Fatalf("后续搜索应复用新配置会话，握手 %d 次，调用 %d 次", newFake.handshakes.Load(), newFake.calls.Load())
	}
}

func TestPutSettingsNotBlockedByHangingOldSessionClose(t *testing.T) {
	deleteEntered := make(chan struct{}, 1)
	releaseDelete := make(chan struct{})

	oldFake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}}
	oldFake.call = func(_ http.ResponseWriter, _ *http.Request, _ map[string]any) string {
		return "旧端点结果"
	}
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			select {
			case deleteEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseDelete:
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
			}
			return
		}
		oldFake.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		close(releaseDelete)
		oldSrv.Close()
	})

	newFake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}}
	newFake.call = func(_ http.ResponseWriter, r *http.Request, _ map[string]any) string {
		if r.Header.Get("x-api-key") != "sensitive-new" {
			t.Error("新端点未收到新密钥")
		}
		return "新端点结果"
	}
	newSrv := httptest.NewServer(newFake)
	t.Cleanup(newSrv.Close)

	c := start(t, oldSrv.URL)
	user := c.user(t)

	// 先建立旧端点会话，确保切换设置时触发旧会话关闭。
	warm, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "预热"})
	if err != nil || warm.GetRawText() != "旧端点结果" {
		t.Fatalf("旧端点预热搜索失败: %v, %v", warm, err)
	}

	routes, err := c.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(routes) != 1 {
		t.Fatalf("没有 Exa 设置接口 %v", err)
	}
	settingsHandler := httpx.RouteHandler(serverv1.NewRouteProviderClient(routes[0].Conn), c.Logger())

	type httpRes struct {
		code int
		body string
	}
	doSettings := func(method, body string) httpRes {
		rec := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(user, method, "/api/exa/settings", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		settingsHandler.ServeHTTP(rec, r)
		return httpRes{code: rec.Code, body: rec.Body.String()}
	}

	startedAt := time.Now()
	putCh := make(chan httpRes, 1)
	go func() {
		putCh <- doSettings(http.MethodPut, fmt.Sprintf(`{"endpoint":"%s","apiKey":"sensitive-new"}`, newSrv.URL))
	}()

	select {
	case <-deleteEntered:
	case <-time.After(time.Second):
		t.Fatal("切换端点后未触发旧会话 DELETE")
	}

	getCh := make(chan httpRes, 1)
	go func() {
		getCh <- doSettings(http.MethodGet, "")
	}()

	type searchRes struct {
		resp *webv1.SearchResponse
		err  error
	}
	searchCh := make(chan searchRes, 1)
	go func() {
		resp, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "新端点查询"})
		searchCh <- searchRes{resp: resp, err: err}
	}()

	deadline := time.After(time.Second)
	var putRes, getRes httpRes
	var sRes searchRes
	var gotPut, gotGet, gotSearch bool
	for !gotPut || !gotGet || !gotSearch {
		select {
		case putRes = <-putCh:
			gotPut = true
		case getRes = <-getCh:
			gotGet = true
		case sRes = <-searchCh:
			gotSearch = true
		case <-deadline:
			t.Fatalf("旧会话 DELETE 挂起阻塞了操作（超过 1s）: put=%t get=%t search=%t", gotPut, gotGet, gotSearch)
		}
	}

	if elapsed := time.Since(startedAt); elapsed >= time.Second {
		t.Fatalf("PUT/GET/Search 总耗时应远小于 1s，实际 %v", elapsed)
	}
	if putRes.code != http.StatusOK || !strings.Contains(putRes.body, newSrv.URL) {
		t.Fatalf("PUT 响应异常: HTTP %d %s", putRes.code, putRes.body)
	}
	if getRes.code != http.StatusOK || !strings.Contains(getRes.body, newSrv.URL) {
		t.Fatalf("GET 响应异常: HTTP %d %s", getRes.code, getRes.body)
	}
	if sRes.err != nil || sRes.resp.GetRawText() != "新端点结果" {
		t.Fatalf("新端点搜索失败: %v, %v", sRes.resp, sRes.err)
	}
}

func TestInvalidEndpointKeepsSettings(t *testing.T) {
	fake := &fakeMCP{t: t, properties: map[string]any{"query": map[string]any{}}}
	fake.call = func(_ http.ResponseWriter, r *http.Request, _ map[string]any) string {
		if r.URL.Path != "/original" || r.Header.Get("x-api-key") != "sensitive-original" {
			t.Error("拒绝非法端点后，搜索应继续使用原端点和密钥")
		}
		return "原文"
	}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	c := start(t, "")
	user, request := c.user(t), c.settings(t)
	request(user, "PUT", `{"endpoint":"`+srv.URL+`/original","apiKey":"sensitive-original"}`, 200)
	for _, endpoint := range []string{
		"https://host:0/mcp", "https://host:65536/mcp", "https://host:/mcp", "https://host:+1/mcp", "http://[::1]:0/mcp",
		"http://127.1/mcp", "http://127.00.0.1/mcp", "http://127.256.0.1/mcp", "http://0x7f000001/mcp",
		"http://127.0.0.1.example/mcp", "http://localhost.example/mcp", "http://[::ffff:127.0.0.1]/mcp",
	} {
		body := request(user, "PUT", `{"endpoint":"`+endpoint+`","api_key":"sensitive-new"}`, 422)
		if !strings.Contains(body, "EXA_ENDPOINT_INVALID") {
			t.Fatalf("非法端点 %s 缺少错误码", endpoint)
		}
	}
	if !strings.Contains(request(user, "GET", "", 200), srv.URL+"/original") {
		t.Fatal("非法端点覆盖了原端点")
	}
	if _, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "查询"}); err != nil {
		t.Fatal(err)
	}
}

func TestRejectCrossOriginRedirect(t *testing.T) {
	var authenticated, leaked atomic.Bool
	var visits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		visits.Add(1)
		if r.Header.Get("x-api-key") != "" {
			leaked.Store(true)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(target.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authenticated.Store(r.Header.Get("x-api-key") == "sensitive")
		http.Redirect(w, r, target.URL+"/other", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(origin.Close)
	c := start(t, origin.URL)
	request := c.settings(t)
	request(c.user(t), "PUT", `{"apiKey":"sensitive"}`, http.StatusOK)
	_, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "查询"})
	if err == nil || !authenticated.Load() || visits.Load() != 0 || leaked.Load() {
		t.Fatalf("应阻止 307 跳转，首跳已认证 %t，目标请求 %d 次，密钥泄漏 %t，错误 %v", authenticated.Load(), visits.Load(), leaked.Load(), err)
	}
}

// SDK 默认会跟随同源跳转，必须由插件自己的重定向策略拦截。
func TestRejectSameOriginRedirect(t *testing.T) {
	var initial, visits atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/mcp" {
			initial.Add(1)
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
			return
		}
		visits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(origin.Close)
	c := start(t, origin.URL+"/mcp")
	_, err := c.Search(t.Context(), &webv1.SearchRequest{Query: "查询"})
	if failure, ok := errs.FromGRPC(err); !ok || failure.Code != "EXA_SEARCH_FAILED" || initial.Load() != 1 || visits.Load() != 0 {
		t.Fatalf("应拒绝同源 307，初始请求 %d 次，目标请求 %d 次，错误 %v", initial.Load(), visits.Load(), err)
	}
}

func TestRejectUnsafeEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"file:///tmp/mcp", "https://key@host/", "https://host/mcp?exaApiKey=secret", "https://host/mcp#fragment", "http://",
		"http://example.org/mcp", "http://localhost.example.org/", "http://127.0.0.1.example.org/", "http://192.168.1.1/", "http://[::]/",
		"https://host:0/mcp", "https://host:65536/mcp", "http://localhost:/mcp", "https://host:+1/mcp",
		"http://127.1/mcp", "http://[::ffff:127.0.0.1]/mcp",
	} {
		var cfg yaml.Node
		if err := cfg.Encode(map[string]string{"endpoint": endpoint}); err != nil {
			t.Fatal(err)
		}
		opts := plugintest.Options{CriticalPluginIDs: []string{"exa"}, ProfileConfig: map[string]yaml.Node{"exa": cfg}}
		if err := plugintest.Start(t, opts, plugintest.NewStorage(t.TempDir()), plugintest.NewEgress(), plugintest.NewSecrets(), plugintest.WithHelper("exa", nil)); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("未拒绝无效端点或回显了凭据 %v", err)
		}
	}
}

func TestAllowedEndpoint(t *testing.T) {
	for _, endpoint := range []string{"https://example.org/mcp", "http://localhost:7788/mcp", "http://127.0.0.1/mcp", "http://[::1]/mcp", "http://127.255.0.1:1/mcp", "https://example.org:65535/mcp"} {
		t.Run(endpoint, func(t *testing.T) { start(t, endpoint) })
	}
}

func TestRejectBlankQuery(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(http.StatusBadRequest) }))
	defer srv.Close()
	c := start(t, srv.URL)
	if _, err := c.Search(t.Context(), &webv1.SearchRequest{Query: " \t"}); err == nil || requests.Load() != 0 {
		t.Fatal("空查询不应建立远端会话")
	}
}
