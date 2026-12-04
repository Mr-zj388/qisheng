//go:build e2e

package e2e

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/testpath"
)

const (
	devConsole = "../bin/qisheng-dev-e2e.exe"
	viteClient = "/plugins/shell/dev/@vite/client"
	viteHMR    = "/plugins/shell/dev/hmr"
)

var viteAddress = regexp.MustCompile(`Vite 已在 (127\.0\.0\.1:[0-9]+) 启动`)

func TestDevelopmentHTTP(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	cmd, supervisor := launchDevelopment(t, ctx, testpath.TempDir(t))
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	devURL, err := waitForConsoleReady(t, ctx, supervisor, client)
	if err != nil {
		t.Fatal(err)
	}
	viteAddr := developmentAddress(t, supervisor)

	// 即使传入正在监听的 Vite 端口，常规构建也不会代理或改变 CSP。
	_, port, err := net.SplitHostPort(viteAddr)
	if err != nil {
		t.Fatal(err)
	}
	release, stop := consoleCommand(ctx, t, *consolePath, "serve", "--profile", "headless", "--data-dir", testpath.TempDir(t))
	release.Env = append(release.Environ(), "QISHENG_VITE_PORT="+port)
	releaseProcess := launchConsole(t, release, stop)
	releaseURL, err := waitForConsoleReady(t, ctx, releaseProcess, client)
	if err != nil {
		t.Fatal(err)
	}
	for _, instance := range []struct {
		name, url string
		dev       bool
	}{{"开发构建", devURL, true}, {"常规构建", releaseURL, false}} {
		t.Run(instance.name, func(t *testing.T) {
			assertDevelopmentGuards(t, ctx, client, instance.url, instance.dev)
		})
	}

	client.CloseIdleConnections()
	if err := interruptConsole(ctx, cmd.Process); err != nil {
		t.Fatal(err)
	}
	if err := waitDevelopmentExit(ctx, supervisor); err != nil {
		t.Fatalf("Ctrl+C 后开发命令应正常退出：%v", err)
	}
	assertListenersClosed(t, ctx, strings.TrimPrefix(devURL, "http://"), viteAddr)
	if !strings.Contains(readConsoleLog(t, supervisor.logPath), "msg=插件已停止 plugin_id=server") {
		t.Fatal("Ctrl+C 后没有完成 Go 插件卸载")
	}
}

func assertDevelopmentGuards(t *testing.T, ctx context.Context, client *http.Client, url string, dev bool) {
	t.Helper()
	host := strings.TrimPrefix(url, "http://")
	const api = "/api/shell/theme-preference"
	const source = "/plugins/shell/dev/plugins/egress/web/src/NetworkSettings.tsx"
	for _, tc := range []struct {
		name, method, path, host, origin, upgrade, protocol, code string
		status                                                    int
	}{
		{name: "API Host", path: api, host: "localhost", status: 400, code: "INVALID_HOST"},
		{name: "API 同机跨源写入", method: "PUT", path: api, origin: "http://127.0.0.1:1", status: 403, code: "CROSS_ORIGIN_REQUEST"},
		{name: "API 未登录", path: api, status: 401, code: "UNAUTHORIZED"},
		{name: "源码 Host", path: source, host: "localhost", status: 400, code: "INVALID_HOST"},
		{name: "API WebSocket", path: api, origin: url, upgrade: "websocket", protocol: "vite-hmr", status: 400, code: "WEBSOCKET_UNSUPPORTED"},
		{name: "HMR 拒绝其他来源", path: viteHMR, origin: "http://127.0.0.1:1", upgrade: "websocket", protocol: "vite-hmr", status: 400, code: "WEBSOCKET_UNSUPPORTED"},
		{name: "HMR 拒绝其他协议", path: viteHMR, origin: url, upgrade: "websocket", protocol: "other", status: 400, code: "WEBSOCKET_UNSUPPORTED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequestWithContext(ctx, tc.method, url+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
				req.Header.Set("Sec-Fetch-Site", "same-origin")
			}
			if tc.upgrade != "" {
				req.Header.Set("Connection", "Upgrade")
				req.Header.Set("Upgrade", tc.upgrade)
				req.Header.Set("Sec-WebSocket-Protocol", tc.protocol)
			}
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			policy := res.Header.Get("Content-Security-Policy")
			if strings.Contains(policy, "connect-src") {
				t.Errorf("错误响应出现开发 CSP：%s", policy)
			}
			assertGuardResponse(t, res, tc.status, tc.code, assertSecurityHeaders(t, res.Header), false)
		})
	}
	for _, path := range []string{"/", viteClient, "/plugins/shell/dev/web/packages/ui-sdk/src/index.ts",
		"/plugins/system/dev/index.js", "/plugins/egress/dev/index.js",
		"/plugins/shell/dev/plugins/system/web/src/PluginListPage.tsx", source} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus := http.StatusUnauthorized
		wantConnect := ""
		if path == "/" || (dev && (path == viteClient || strings.HasPrefix(path, "/plugins/shell/dev/web/"))) {
			wantStatus = http.StatusOK
		}
		if dev && path == "/" {
			wantConnect = "; connect-src 'self' ws://" + host + viteHMR
		}
		nonce := assertSecurityHeaders(t, res.Header)
		plainCSP := "default-src 'self'; script-src 'self' 'nonce-" + nonce +
			"'; style-src 'self' 'nonce-" + nonce + "'; frame-ancestors 'none'; object-src 'none'; base-uri 'none'; form-action 'self'"
		if res.StatusCode != wantStatus || res.Header.Get("Content-Security-Policy") != plainCSP+wantConnect {
			t.Errorf("%s 返回状态 %d 与 CSP %q，期望 %d 与 %q", path, res.StatusCode, res.Header.Get("Content-Security-Policy"), wantStatus, plainCSP+wantConnect)
		}
		_ = res.Body.Close()
	}
	if !dev {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+viteHMR, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", url)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		req.Header.Set("Sec-WebSocket-Protocol", "vite-hmr")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		assertGuardResponse(t, res, http.StatusBadRequest, "WEBSOCKET_UNSUPPORTED", "", false)
	}
}

func TestDevelopmentStopsViteOnBackendExit(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	data := testpath.TempDir(t)
	if err := os.WriteFile(filepath.Join(data, "config.yaml"), []byte("plugins: {server: {readHeaderTimeoutMs: -1}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, process := launchDevelopment(t, ctx, data)
	var exit *exec.ExitError
	if err := waitDevelopmentExit(ctx, process); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("Go 启动失败后开发命令应以状态码 1 退出：%v", err)
	}
	assertListenersClosed(t, ctx, developmentAddress(t, process))
}

func launchDevelopment(t *testing.T, ctx context.Context, data string) (*exec.Cmd, *consoleProcess) {
	t.Helper()
	binary, err := filepath.Abs(devConsole)
	if err != nil {
		t.Fatal(err)
	}
	cmd, stop := consoleCommand(ctx, t, "node", "scripts/dev.mjs", binary, data)
	cmd.Dir = ".."
	return cmd, launchConsole(t, cmd, stop)
}

func developmentAddress(t *testing.T, process *consoleProcess) string {
	t.Helper()
	match := viteAddress.FindStringSubmatch(readConsoleLog(t, process.logPath))
	if len(match) == 0 {
		t.Fatal("开发命令没有报告 Vite 的监听地址")
	}
	return match[1]
}

func waitDevelopmentExit(ctx context.Context, process *consoleProcess) error {
	select {
	case <-process.exited:
		return process.waitErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func assertListenersClosed(t *testing.T, ctx context.Context, addresses ...string) {
	t.Helper()
	for _, address := range addresses {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp4", address)
		if err == nil {
			_ = conn.Close()
			t.Errorf("%s 仍在监听", address)
		}
	}
}
