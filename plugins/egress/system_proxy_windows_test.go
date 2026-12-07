package egress_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/egress"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
)

func TestEgressSystemPAC(t *testing.T) {
	const environment = "http://env-proxy.test:8080"
	t.Setenv("HTTP_PROXY", environment)
	t.Setenv("NO_PROXY", "")
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "pac-proxy.test" || r.URL.Path != "/probe" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, "来自 PAC 的代理")
	}))
	defer proxy.Close()
	pac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/proxy.pac" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		_, _ = fmt.Fprintf(w, `function FindProxyForURL(url, host) {
			if (host === "pac-proxy.test") return "PROXY %s";
			return "DIRECT";
		}`, strings.TrimPrefix(proxy.URL, "http://"))
	}))
	defer pac.Close()
	p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{ReadConfig: func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{
			AutoDetect: true, PACURL: pac.URL + "/proxy.pac", Proxy: "manual-proxy.test:8080", Bypass: "pac-proxy.test",
		}, nil
	}}))

	assertEgressRoute(t, p.route, "http://pac-proxy.test/probe", proxy.URL)
	assertEgressRoute(t, p.route, "http://pac-direct.test/probe", "")
	assertEgressBody(t, t.Context(), p.client, "http://pac-proxy.test/probe", "来自 PAC 的代理")

	p = startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{ReadConfig: func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{PACURL: pac.URL + "/missing.pac", Proxy: "manual-proxy.test:8080"}, nil
	}}))
	assertEgressRoute(t, p.route, "http://pac-proxy.test/probe", "http://manual-proxy.test:8080")
}

func TestEgressSystemManualProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://env-proxy.test:8080")
	t.Setenv("NO_PROXY", "")
	p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{ReadConfig: func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{
			PACURL: "https://user:example-password@config.test/proxy.pac?secret=example-token#private",
			Proxy:  "http=plain.test:8080; HTTPS=https://user:example-password@secure.test:8443",
			Bypass: "<LOCAL>;*.corp.test, exact.test  https://port.test:443 [2001:db8::1]:8080",
		}, nil
	}}))
	request := httptest.NewRequestWithContext(p.server.userContext(t.Context()), http.MethodGet, "/api/egress/settings", nil)
	response := httptest.NewRecorder()
	egressSettingsHandler(t, p.server.host).ServeHTTP(response, request)
	body := response.Body.String()
	if response.Code != http.StatusOK || strings.Contains(body, "example-password") || strings.Contains(body, "example-token") || strings.Contains(body, "#private") {
		t.Fatal("网络设置应成功返回并省略系统代理和 PAC 地址中的敏感信息")
	}
	var payload struct {
		Data struct {
			SystemProxy struct{ PACURL, HTTPProxyAddress, HTTPSProxyAddress string }
		}
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	config := payload.Data.SystemProxy
	if config.PACURL != "https://config.test/proxy.pac" || config.HTTPProxyAddress != "http://plain.test:8080" ||
		config.HTTPSProxyAddress != "https://secure.test:8443" {
		t.Errorf("网络设置返回了错误的系统代理地址：%+v", config)
	}

	// 单独注入手动配置，避免测试读取网络设置后还去请求示例 PAC 地址。
	p = startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{ReadConfig: func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{
			Proxy:  "http=plain.test:8080; HTTPS=https://secure.test:8443",
			Bypass: "<LOCAL>;*.corp.test, exact.test  https://port.test:443 [2001:db8::1]:8080",
		}, nil
	}}))
	for _, tc := range []struct{ target, proxy string }{
		{"https://Intranet", ""},
		{"https://intranet.", "https://secure.test:8443"},
		{"https://intranet.test", "https://secure.test:8443"},
		{"https://service.CORP.test", ""},
		{"https://corp.test", "https://secure.test:8443"},
		{"http://exact.test", ""},
		{"http://sub.exact.test", "http://plain.test:8080"},
		{"https://port.test", ""},
		{"http://port.test", "http://plain.test:8080"},
		{"http://port.test:443", "http://plain.test:8080"},
		{"http://[2001:db8::1]:8080", ""},
		{"http://[2001:db8::1]:8081", "http://plain.test:8080"},
	} {
		assertEgressRoute(t, p.route, tc.target, tc.proxy)
	}
}

func TestEgressSystemProxyConfigReadFailure(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	t.Run("读取设置", func(t *testing.T) {
		p := startEgressWithLogger(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{ReadConfig: func() (egress.SystemProxyConfig, error) {
			return egress.SystemProxyConfig{}, fmt.Errorf("https://sensitive-pac.test/proxy.pac; http://sensitive-proxy.test:8080: %w", syscall.Errno(5))
		}}), logger)
		request := httptest.NewRequestWithContext(p.server.userContext(t.Context()), http.MethodGet, "/api/egress/settings", nil)
		response := httptest.NewRecorder()
		egressSettingsHandler(t, p.server.host).ServeHTTP(response, request)
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"systemProxy"`) {
			t.Fatalf("读取系统配置失败时应保留其他设置并省略 systemProxy，HTTP %d", response.Code)
		}
		if strings.Contains(response.Body.String(), "sensitive-") {
			t.Fatal("响应不得包含原始代理地址")
		}
	})
	if strings.Contains(logs.String(), "sensitive-") {
		t.Fatal("日志不得包含原始代理地址")
	}
	if !strings.Contains(logs.String(), "读取系统代理配置失败") || !strings.Contains(logs.String(), "error_code=WIN32_5") {
		t.Fatal("插件日志缺少系统配置读取失败的 Win32 错误码")
	}
}

func TestEgressSystemProxyTimeout(t *testing.T) {
	const target = "http://blocked.test/"
	const fallback = "http://env-proxy.test:8080"
	t.Setenv("HTTP_PROXY", fallback)
	t.Setenv("ALL_PROXY", "")
	t.Setenv("NO_PROXY", "")
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		var attempts atomic.Int32
		p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{
			ReadConfig: func() (egress.SystemProxyConfig, error) {
				return egress.SystemProxyConfig{PACURL: "http://config.test/proxy.pac", AutoDetect: true, Proxy: "manual.test:8080"}, nil
			},
			ResolveAutomatic: func(ctx context.Context, target *url.URL, pacURL string) (*url.URL, error) {
				if pacURL == "" {
					t.Error("PAC 耗尽预算后仍开始了 WPAD")
				}
				if target.Hostname() == "blocked.test" && attempts.Add(1) == 1 {
					close(started)
					<-ctx.Done()
					return nil, ctx.Err()
				}
				return &url.URL{Scheme: "http", Host: "proxy.test:8080"}, nil
			},
		}))
		type result struct {
			proxy string
			err   error
		}
		results := make(chan result, 2)
		lookup := func(address string) {
			route, err := p.route.ResolveRoute(t.Context(), &egressv1.ResolveRouteRequest{Url: address})
			results <- result{route.GetProxyUrl(), err}
		}
		start := time.Now()
		go lookup(target)
		<-started
		go lookup(target + "other-path")
		assertEgressRoute(t, p.route, "http://independent.test/", "http://proxy.test:8080")
		if time.Since(start) >= 5*time.Second {
			t.Fatal("其他来源必须在慢请求超时前返回")
		}
		time.Sleep(5*time.Second - time.Nanosecond)
		synctest.Wait()
		if len(results) != 0 {
			t.Fatal("同一来源的并发请求应共同等待解析截止时间")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		for range 2 {
			select {
			case got := <-results:
				if got.err != nil || got.proxy != fallback {
					t.Fatalf("截止时间后应回退环境代理，实际为 %+v", got)
				}
			default:
				t.Fatal("解析截止时尚未返回回退路由")
			}
		}
		t.Setenv("HTTP_PROXY", "")
		time.Sleep(5*time.Second - time.Nanosecond)
		assertEgressRoute(t, p.route, target, "")
		time.Sleep(time.Nanosecond)
		assertEgressRoute(t, p.route, target, "http://proxy.test:8080")
		if attempts.Load() != 2 {
			t.Fatalf("相同来源只需一次在途解析和一次重试，实际解析 %d 次", attempts.Load())
		}
	})
}

func TestEgressSystemProxyCache(t *testing.T) {
	const target = "http://cache.test/a"
	const fallback = "http://env-proxy.test:8080"
	t.Setenv("HTTP_PROXY", fallback)
	t.Setenv("NO_PROXY", "")
	var elapsed atomic.Int64
	var resolutions atomic.Int32
	start := time.Now()
	p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{ReadConfig: func() (egress.SystemProxyConfig, error) {
		attempt := resolutions.Add(1)
		if attempt == 5 {
			return egress.SystemProxyConfig{}, errors.New("测试系统代理读取失败")
		}
		return egress.SystemProxyConfig{Proxy: fmt.Sprintf("proxy-%d.test:8080", attempt)}, nil
	}, Now: func() time.Time { return start.Add(time.Duration(elapsed.Load()) * time.Second) }}))

	assertEgressRoute(t, p.route, target, "http://proxy-1.test:8080")
	elapsed.Store(59)
	assertEgressRoute(t, p.route, "http://CACHE.test:80/b?value=1", "http://proxy-1.test:8080")
	assertEgressRoute(t, p.route, "http://cache.test:8080/a", "http://proxy-2.test:8080")
	assertEgressRoute(t, p.route, "https://cache.test/a", "http://proxy-3.test:8080")
	assertEgressRoute(t, p.route, "http://other.test/a", "http://proxy-4.test:8080")
	elapsed.Store(60)
	assertEgressRoute(t, p.route, target, fallback)
	elapsed.Store(64)
	assertEgressRoute(t, p.route, target, fallback)
	elapsed.Store(65)
	assertEgressRoute(t, p.route, target, "http://proxy-6.test:8080")
	p.save(t, "PROXY_MODE_SYSTEM", "", "bypass.test", "")
	assertEgressRoute(t, p.route, target, "http://proxy-7.test:8080")
}

func TestEgressSystemProxyConcurrentRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const target = "http://concurrent.test/"
		started := make(chan int32, 2)
		release := make(chan struct{})
		defer close(release)
		var resolutions atomic.Int32
		p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", egress.SystemProxyOptions{ReadConfig: func() (egress.SystemProxyConfig, error) {
			attempt := resolutions.Add(1)
			started <- attempt
			<-release
			return egress.SystemProxyConfig{Proxy: fmt.Sprintf("proxy-%d.test:8080", attempt)}, nil
		}}))
		type result struct {
			proxy string
			err   error
		}
		results := make(chan result, 2)
		for _, address := range []string{target, target + "other-path"} {
			go func() {
				route, err := p.route.ResolveRoute(t.Context(), &egressv1.ResolveRouteRequest{Url: address})
				results <- result{route.GetProxyUrl(), err}
			}()
			if address == target {
				<-started
			}
		}
		synctest.Wait()
		if len(started) != 0 || len(results) != 0 {
			t.Fatal("并发请求应等待正在解析的系统代理")
		}
		// 保存必须在 WinHTTP 返回前完成，并使在途解析的旧结果失效。
		p.save(t, "PROXY_MODE_SYSTEM", "", "bypass.test", "")
		for range 2 {
			release <- struct{}{}
		}
		for range 2 {
			got := <-results
			if got.err != nil || got.proxy != "http://proxy-2.test:8080" {
				t.Fatalf("保存后同一来源应共享新解析，实际路由 %+v", got)
			}
		}
		if resolutions.Load() != 2 {
			t.Fatalf("保存前后同一来源各解析一次，实际解析 %d 次", resolutions.Load())
		}
	})
}
