package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	"github.com/Mr-zj388/qisheng/plugins/egress"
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
	p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{
			AutoDetect: true, PACURL: pac.URL + "/proxy.pac", Proxy: "manual-proxy.test:8080", Bypass: "pac-proxy.test",
		}, nil
	}, time.Now))

	assertEgressRoute(t, p.route, "http://pac-proxy.test/probe", proxy.URL)
	assertEgressRoute(t, p.route, "http://pac-direct.test/probe", "")
	assertEgressBody(t, t.Context(), p.client, "http://pac-proxy.test/probe", "来自 PAC 的代理")

	p = startEgressWith(t, egress.NewWithSystemProxy("0.0.0", func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{PACURL: pac.URL + "/missing.pac", Proxy: "manual-proxy.test:8080"}, nil
	}, time.Now))
	assertEgressRoute(t, p.route, "http://pac-proxy.test/probe", "http://manual-proxy.test:8080")
}

func TestEgressSystemManualProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://env-proxy.test:8080")
	t.Setenv("NO_PROXY", "")
	p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{
			PACURL: "https://user:example-password@config.test/proxy.pac?secret=example-token#private",
			Proxy:  "http=plain.test:8080; HTTPS=https://user:example-password@secure.test:8443",
			Bypass: "<LOCAL>;*.corp.test, exact.test  https://port.test:443 [2001:db8::1]:8080",
		}, nil
	}, time.Now))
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
	p = startEgressWith(t, egress.NewWithSystemProxy("0.0.0", func() (egress.SystemProxyConfig, error) {
		return egress.SystemProxyConfig{
			Proxy:  "http=plain.test:8080; HTTPS=https://secure.test:8443",
			Bypass: "<LOCAL>;*.corp.test, exact.test  https://port.test:443 [2001:db8::1]:8080",
		}, nil
	}, time.Now))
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
		{"http://[2001:db8::1]:8080", ""},
		{"http://[2001:db8::1]:8081", "http://plain.test:8080"},
	} {
		assertEgressRoute(t, p.route, tc.target, tc.proxy)
	}
}

func TestEgressSystemProxyCache(t *testing.T) {
	const target = "http://cache.test/a"
	const fallback = "http://env-proxy.test:8080"
	t.Setenv("HTTP_PROXY", fallback)
	t.Setenv("NO_PROXY", "")
	var elapsed atomic.Int64
	var resolutions atomic.Int32
	start := time.Now()
	p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", func() (egress.SystemProxyConfig, error) {
		attempt := resolutions.Add(1)
		if attempt == 5 {
			return egress.SystemProxyConfig{}, errors.New("测试系统代理读取失败")
		}
		return egress.SystemProxyConfig{Proxy: fmt.Sprintf("proxy-%d.test:8080", attempt)}, nil
	}, func() time.Time { return start.Add(time.Duration(elapsed.Load()) * time.Second) }))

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
		started := make(chan int32, 4)
		release := make(chan struct{})
		defer close(release)
		var resolutions atomic.Int32
		p := startEgressWith(t, egress.NewWithSystemProxy("0.0.0", func() (egress.SystemProxyConfig, error) {
			attempt := resolutions.Add(1)
			started <- attempt
			<-release
			return egress.SystemProxyConfig{Proxy: fmt.Sprintf("proxy-%d.test:8080", attempt)}, nil
		}, time.Now))
		type result struct {
			proxy string
			err   error
		}
		results := make(chan result, 3)
		for _, address := range []string{target, target + "other-path", "http://another.test/"} {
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
		for range 3 {
			release <- struct{}{}
		}
		seen := make(map[string]int)
		for range 3 {
			got := <-results
			if got.err != nil {
				t.Fatal(got.err)
			}
			seen[got.proxy]++
		}
		if resolutions.Load() != 3 || len(seen) != 2 || seen["http://proxy-2.test:8080"]+seen["http://proxy-3.test:8080"] != 3 {
			t.Fatalf("保存后每个来源应共享一次新解析，实际路由 %v，解析 %d 次", seen, resolutions.Load())
		}
	})
}
