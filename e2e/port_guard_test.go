//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const portGuardProbePath = "/api/server/route-probe"

var cspNonceSource = regexp.MustCompile(`^'nonce-[A-Za-z0-9+/_-]{22,}={0,2}'$`)

func TestConsoleGuardsLocalHTTP(t *testing.T) {
	testConsoleServe(t, *probePath, false, func(ctx context.Context, client *http.Client, baseURL string) {
		loginWithProbe(t, ctx, client, baseURL)
		host := strings.TrimPrefix(baseURL, "http://")
		_, port, err := net.SplitHostPort(host)
		if err != nil {
			t.Fatal(err)
		}
		otherPort := "1"
		if port == otherPort {
			otherPort = "2"
		}
		otherOrigin := "http://127.0.0.1:" + otherPort
		nonces := make(map[string]bool)
		verify := func(t *testing.T, response *http.Response, wantStatus int, wantError string, checkPluginNonce bool) {
			t.Helper()
			nonce := assertSecurityHeaders(t, response.Header)
			if nonces[nonce] {
				t.Error("不同响应复用了同一个 nonce")
			}
			nonces[nonce] = true
			assertGuardResponse(t, response, wantStatus, wantError, nonce, checkPluginNonce)
		}
		for _, tc := range []struct {
			name, method, path, host, fetchSite, origin, errorCode string
			status                                                 int
		}{
			{name: "健康检查", path: "/healthz", status: http.StatusOK},
			{name: "就绪检查", path: "/readyz", status: http.StatusOK},
			{name: "未知接口路由", path: "/api/unknown", status: http.StatusNotFound, errorCode: "NOT_FOUND"},
			{name: "健康检查拒绝不支持的方法", method: http.MethodPost, path: "/healthz", status: http.StatusMethodNotAllowed, errorCode: "METHOD_NOT_ALLOWED"},
			{name: "localhost", host: "localhost:" + port, status: http.StatusBadRequest, errorCode: "INVALID_HOST"},
			{name: "伪造域名", host: "example.test:" + port, status: http.StatusBadRequest, errorCode: "INVALID_HOST"},
			{name: "其他端口的 Host", host: "127.0.0.1:" + otherPort, status: http.StatusBadRequest, errorCode: "INVALID_HOST"},
			{name: "没有端口的 Host", host: "127.0.0.1", status: http.StatusBadRequest, errorCode: "INVALID_HOST"},
			{name: "跨站 POST", method: http.MethodPost, fetchSite: "cross-site", status: http.StatusForbidden, errorCode: "CROSS_ORIGIN_REQUEST"},
			{name: "同站跨源 POST", method: http.MethodPost, fetchSite: "same-site", status: http.StatusForbidden, errorCode: "CROSS_ORIGIN_REQUEST"},
			{name: "其他端口的 Origin", method: http.MethodPost, origin: otherOrigin, status: http.StatusForbidden, errorCode: "CROSS_ORIGIN_REQUEST"},
			{name: "不同协议的 Origin", method: http.MethodPost, origin: "https://" + host, status: http.StatusForbidden, errorCode: "CROSS_ORIGIN_REQUEST"},
			{name: "来源头互相矛盾", method: http.MethodPost, fetchSite: "same-origin", origin: otherOrigin, status: http.StatusForbidden, errorCode: "CROSS_ORIGIN_REQUEST"},
			{name: "同源 POST", method: http.MethodPost, fetchSite: "same-origin", origin: baseURL, status: http.StatusOK},
			{name: "仅带同源 Origin 的 POST", method: http.MethodPost, origin: baseURL, status: http.StatusOK},
			{name: "不带浏览器来源头的 POST", method: http.MethodPost, status: http.StatusOK},
			{name: "跨源预检无 CORS 响应头", method: http.MethodOptions, fetchSite: "same-site", origin: otherOrigin, status: http.StatusMethodNotAllowed},
			{name: "跨站读取健康检查", path: "/healthz", fetchSite: "cross-site", origin: otherOrigin, status: http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				path := tc.path
				if path == "" {
					path = portGuardProbePath
				}
				req, err := http.NewRequestWithContext(ctx, tc.method, baseURL+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				req.Host = tc.host
				if tc.fetchSite != "" {
					req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
				}
				if tc.origin != "" {
					req.Header.Set("Origin", tc.origin)
				}
				if tc.method == http.MethodOptions {
					req.Header.Set("Access-Control-Request-Method", http.MethodPost)
				}
				req.Header.Set("X-Qisheng-Csp-Nonce", "client-supplied")
				req.Header.Set("Connection", "X-Qisheng-Csp-Nonce")
				response, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = response.Body.Close() }()
				verify(t, response, tc.status, tc.errorCode, tc.method == http.MethodPost && tc.status == http.StatusOK)
			})
		}
		for _, tc := range []struct {
			name, wire, errorCode string
			status                int
			protocolError         bool
		}{
			{name: "HTTP/1.0 缺失 Host", wire: "GET /healthz HTTP/1.0\r\n\r\n", errorCode: "INVALID_HOST", status: http.StatusBadRequest},
			{name: "HTTP/1.1 完全缺失 Host", wire: "GET /healthz HTTP/1.1\r\n\r\n", status: http.StatusBadRequest, protocolError: true},
			{name: "HTTP/1.1 空 Host", wire: "GET /healthz HTTP/1.1\r\nHost:\r\nConnection: close\r\n\r\n", errorCode: "INVALID_HOST", status: http.StatusBadRequest},
			{name: "拒绝绝对形式的请求目标", wire: "GET " + baseURL + "/healthz HTTP/1.1\r\nHost: example.test\r\nConnection: close\r\n\r\n", errorCode: "INVALID_HOST", status: http.StatusBadRequest},
			{name: "全局 OPTIONS 也检查 Host", wire: "OPTIONS * HTTP/1.1\r\nHost: localhost:" + port + "\r\nConnection: close\r\n\r\n", errorCode: "INVALID_HOST", status: http.StatusBadRequest},
			{name: "全局 OPTIONS 接受正确的 Host", wire: "OPTIONS * HTTP/1.1\r\nHost: " + host + "\r\nConnection: close\r\n\r\n", status: http.StatusOK},
		} {
			t.Run(tc.name, func(t *testing.T) {
				conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", host)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				if _, err := io.WriteString(conn, tc.wire); err != nil {
					t.Fatal(err)
				}
				response, err := http.ReadResponse(bufio.NewReader(conn), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = response.Body.Close() }()
				if tc.protocolError {
					if response.StatusCode != tc.status {
						t.Errorf("协议层返回 %d，期望 %d", response.StatusCode, tc.status)
					}
					return
				}
				verify(t, response, tc.status, tc.errorCode, false)
			})
		}
	})
}

func assertSecurityHeaders(t *testing.T, header http.Header) string {
	t.Helper()
	for name, want := range map[string]string{
		"Cross-Origin-Resource-Policy": "same-origin",
		"X-Content-Type-Options":       "nosniff",
		"Referrer-Policy":              "no-referrer",
	} {
		if got := header.Values(name); !slices.Equal(got, []string{want}) {
			t.Errorf("%s = %v，期望 %q", name, got, want)
		}
	}
	for name := range header {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "access-control-") || strings.HasPrefix(lower, "x-qisheng-") {
			t.Errorf("HTTP 响应包含不应公开的响应头 %s", name)
		}
	}
	policies := header.Values("Content-Security-Policy")
	if len(policies) != 1 {
		t.Fatalf("期望一个 CSP 响应头，实际为 %v", policies)
	}
	directives := make(map[string][]string)
	for directive := range strings.SplitSeq(policies[0], ";") {
		fields := strings.Fields(directive)
		if len(fields) != 0 {
			directives[fields[0]] = fields[1:]
		}
	}
	for name, want := range map[string]string{
		"default-src": "'self'", "form-action": "'self'", "frame-ancestors": "'none'", "object-src": "'none'", "base-uri": "'none'",
	} {
		if got := directives[name]; !slices.Equal(got, []string{want}) {
			t.Errorf("CSP %s = %v，期望 %s", name, got, want)
		}
	}
	scriptSrc := directives["script-src"]
	if len(scriptSrc) != 2 || scriptSrc[0] != "'self'" || !cspNonceSource.MatchString(scriptSrc[1]) {
		t.Fatalf("CSP script-src 未限制为本机和有效 nonce：%v", scriptSrc)
	}
	if !slices.Equal(directives["style-src"], scriptSrc) {
		t.Errorf("CSP style-src 未使用与 script-src 相同的来源和 nonce：%v", directives["style-src"])
	}
	return strings.TrimSuffix(strings.TrimPrefix(scriptSrc[1], "'nonce-"), "'")
}

func assertGuardResponse(t *testing.T, response *http.Response, wantStatus int, wantError, nonce string, checkPluginNonce bool) {
	t.Helper()
	defer func() {
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Error(err)
		}
	}()
	if response.StatusCode != wantStatus {
		t.Errorf("HTTP 状态为 %d，期望 %d", response.StatusCode, wantStatus)
	}
	requestID := response.Header.Get("X-Request-Id")
	if id, err := uuid.Parse(requestID); err != nil || id.Version() != 7 {
		t.Errorf("X-Request-Id 不是 UUIDv7：%q", requestID)
	}
	if wantError == "" && !checkPluginNonce {
		return
	}
	var body struct {
		Code      int             `json:"code"`
		Message   string          `json:"message"`
		Data      json.RawMessage `json:"data"`
		ErrorCode string          `json:"errorCode"`
		TraceID   string          `json:"traceId"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if wantError != "" && (body.Code != wantStatus || body.Message == "" || string(body.Data) != "null" || body.ErrorCode != wantError || body.TraceID != requestID) {
		t.Errorf("统一错误响应不符：%+v", body)
	}
	if checkPluginNonce && (body.Code != wantStatus || string(body.Data) != strconv.Quote(nonce)) {
		t.Errorf("插件返回的 nonce 与 CSP 不同：%s", body.Data)
	}
}
