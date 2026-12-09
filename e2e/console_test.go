//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
	"github.com/google/uuid"
)

var (
	consolePath    = flag.String("qisheng-bin", "../bin/qisheng.exe", "控制台版路径")
	probePath      = flag.String("qisheng-e2e-bin", "../bin/qisheng-e2e.exe", "带端到端探针的控制台版路径")
	consoleVersion = flag.String("qisheng-version", "0.0.0-dev", "预期版本号")
	addressLine    = regexp.MustCompile(`(?m)plugin_id=server addr=(127\.0\.0\.1:[0-9]+)\r?$`)
)

func TestConsoleCommands(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "帮助", want: []string{"qisheng [command]", "serve", "open", "status", "version"}},
		{name: "版本", args: []string{"version"}, want: []string{*consoleVersion}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			output, err := exec.CommandContext(ctx, *consolePath, tc.args...).Output()
			if err != nil {
				t.Fatalf("运行命令失败：%v", err)
			}
			if tc.name == "版本" && strings.TrimSpace(string(output)) != *consoleVersion {
				t.Fatalf("版本输出为 %q，期望 %s", output, *consoleVersion)
			}
			if tc.name == "帮助" && strings.Contains(string(output), "plugin-host") {
				t.Errorf("内部宿主命令不应出现在帮助中：%s", output)
			}
			for _, fragment := range tc.want {
				if !strings.Contains(string(output), fragment) {
					t.Errorf("命令输出缺少 %q：%s", fragment, output)
				}
			}
		})
	}
}

func TestConsolePluginHostRequiresHandshake(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, *consolePath, "plugin-host", "--plugin", "storage")
	cmd.Env = append(cmd.Environ(), "PLUGIN_CLIENT_CERT=", "PLUGIN_MULTIPLEX_GRPC=")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 ||
		!strings.Contains(string(exit.Stderr), "必须由启用自动双向 TLS 和 Broker 复用的宿主启动") {
		t.Fatalf("直接调用宿主命令应拒绝启动：标准输出 %q，错误 %v", out, err)
	}
}

func TestConsoleStatusWithoutInstance(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, *consolePath, "status", "--data-dir", testpath.TempDir(t))
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(out) != 0 ||
		!strings.Contains(string(exit.Stderr), "无法连接运行中的奇胜，请先运行 qisheng serve") {
		t.Fatalf("没有实例时应在标准错误提示并以 1 退出：%q，%v", out, err)
	}
}

func TestConsoleStatusShowsDisabledPluginAndExecutionMode(t *testing.T) {
	dataDir := testpath.TempDir(t)
	config := []byte("plugins:\n  projects: {enabled: false}\n")
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	testConsoleServeInDataDir(t, *consolePath, dataDir, false, func(ctx context.Context, client *http.Client, url string) {
		status, _, err := request(ctx, client, http.MethodGet, url+"/readyz")
		if err != nil || status != http.StatusOK {
			t.Fatalf("停用非关键插件后 /readyz 应仍就绪：HTTP %d，%v", status, err)
		}
		out, err := exec.CommandContext(ctx, *consolePath, "status", "--data-dir", dataDir).CombinedOutput()
		if err != nil || !strings.Contains(string(out), "projects\t已停用\t进程内") ||
			!strings.Contains(string(out), "conversations\t等待依赖\t进程内") {
			t.Fatalf("状态命令未展示停用、等待依赖与运行方式：%s，%v", out, err)
		}
	})
}

func TestConsoleServe(t *testing.T) {
	for _, tc := range []struct {
		name       string
		withConfig bool
	}{
		{name: "首次启动"},
		{name: "加载用户配置", withConfig: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testConsoleServe(t, *consolePath, tc.withConfig, func(ctx context.Context, client *http.Client, url string) {
				for _, path := range []string{"/readyz", "/healthz"} {
					status, _, err := request(ctx, client, http.MethodPost, url+path)
					if err != nil || status != http.StatusMethodNotAllowed {
						t.Errorf("POST %s 返回 %d，期望 %d，错误 %v", path, status, http.StatusMethodNotAllowed, err)
					}
				}
			})
		})
	}
}

func TestConsoleServesPluginRoute(t *testing.T) {
	testConsoleServe(t, *probePath, false, func(ctx context.Context, client *http.Client, url string) {
		loginWithProbe(t, ctx, client, url)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/api/server/route-probe?message=hello%2Bworld", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		var body struct {
			Code int    `json:"code"`
			Data string `json:"data"`
		}
		id, idErr := uuid.Parse(res.Header.Get("X-Request-Id"))
		if err := json.NewDecoder(res.Body).Decode(&body); err != nil || idErr != nil || id.Version() != 7 ||
			res.StatusCode != http.StatusOK || body.Code != http.StatusOK || body.Data != "hello+world" {
			t.Fatalf("控制台插件路由响应不符：%d %v %+v (%v)", res.StatusCode, res.Header, body, err)
		}
	})
}

func testConsoleServe(t *testing.T, path string, withConfig bool, verify func(context.Context, *http.Client, string)) {
	t.Helper()
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	if withConfig {
		if err := os.Mkdir(dataDir, 0o700); err != nil {
			t.Fatal(err)
		}
		config := []byte("plugins:\n  server: {readHeaderTimeoutMs: 200}\n  secrets: {&mode mode: in_process}\n  desktop: {*mode : in_process, enabled: false}\n")
		if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), config, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	testConsoleServeInDataDir(t, path, dataDir, withConfig, verify)
}

func testConsoleServeInDataDir(t *testing.T, path, dataDir string, withConfig bool, verify func(context.Context, *http.Client, string)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	dir := t.TempDir()
	binary, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	cmd, stop := consoleCommand(ctx, t, binary, "serve", "--data-dir", dataDir)
	defer stop()
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "QISHENG_PROFILE=", "QISHENG_DATA_DIR="+filepath.Join(dir, "unused"))

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	process := launchConsole(t, cmd, stop)
	url, err := waitForConsoleReady(t, ctx, process, client)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		t.Errorf("指定的数据目录未初始化：%v", err)
	}
	if withConfig {
		if log := readConsoleLog(t, process.logPath); !strings.Contains(log, "level=WARN msg=忽略当前组合未启用插件的用户配置 plugin_id=desktop") {
			t.Errorf("用户配置引用未启用插件时应告警，且 server 照常就绪：%s", log)
		}
		assertReadHeaderTimeout(t, ctx, strings.TrimPrefix(url, "http://"))
	}
	verify(ctx, client, url)
	client.CloseIdleConnections()

	if err := interruptConsole(ctx, cmd.Process); err != nil {
		t.Fatalf("发送 Ctrl+C 失败：%v", err)
	}
	select {
	case <-process.exited:
		if process.waitErr != nil {
			t.Fatalf("Ctrl+C 后应正常退出：%v", process.waitErr)
		}
	case <-ctx.Done():
		t.Fatal("Ctrl+C 后进程未在限定时间内退出")
	}
	if log := readConsoleLog(t, process.logPath); !strings.Contains(log, "msg=插件已停止 plugin_id=server") {
		t.Errorf("退出时未确认 server 停止：%s", log)
	}
}

func assertReadHeaderTimeout(t *testing.T, ctx context.Context, addr string) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// 组合默认等待 5 秒，用户配置覆盖为 200 毫秒。
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: "); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Errorf("请求头读取应在用户配置的超时后关闭连接：%v", err)
	}
}

func TestConsoleRejectsInvalidUserConfig(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		profile      string
		want         []string
	}{
		{"关键插件字段无效", "plugins: {server: {readHeaderTimeoutMs: -1}}", "headless", []string{"关键插件 server 启动失败", "/properties/readHeaderTimeoutMs"}},
		{"用户配置设定关键标记", "plugins: {server: {critical: false}}", "headless", []string{"关键插件 server 启动失败", "critical"}},
		{"用户配置停用受保护插件", "plugins: {system: {enabled: false}}", "headless", []string{"plugins.system.enabled", "受保护插件不能停用"}},
		{"用户配置重复键不能掩盖停用受保护插件", "plugins: {system: {enabled: false, example: 1, example: 2}}", "headless", []string{"config.yaml", "第 1 行", `重复键 "example"`}},
		{"用户配置顶层别名重复键", "&k plugins: {system: {enabled: false}}\n*k : {system: {enabled: true}}", "headless", []string{"config.yaml", "第 2 行", `重复键 "plugins"`}},
		{"用户配置插件映射别名重复键", "plugins:\n  &k system: {enabled: false}\n  *k : {enabled: true}", "headless", []string{"config.yaml", "第 3 行", `重复键 "system"`}},
		{"用户配置别名重复键不能覆盖受保护插件启停", "plugins:\n  system: {&k enabled: false, *k : true}", "headless", []string{"config.yaml", "第 2 行", `重复键 "enabled"`}},
		{"未选中插件的启停不能为 null", "plugins: {desktop: {enabled: null}}", "headless", []string{"config.yaml", "plugins.desktop.enabled", "必须是布尔值"}},
		{"未选中插件的运行方式不能为 null", "plugins: {desktop: {mode: null}}", "headless", []string{"config.yaml", "plugins.desktop.mode", "out_of_process"}},
		{"用户配置停用关键插件", "plugins: {storage: {enabled: false}}", "headless", []string{"plugins.storage.enabled", "受保护插件不能停用"}},
		{"插件启停配置必须是布尔值", `plugins: {projects: {enabled: "false"}}`, "headless", []string{"plugins.projects.enabled", "必须是布尔值"}},
		{"插件启停不能为 null", "plugins: {system: {enabled: null}}", "headless", []string{"config.yaml", "plugins.system.enabled", "必须是布尔值"}},
		{"运行方式必须使用约定值", "plugins: {secrets: {mode: external}}", "headless", []string{"plugins.secrets.mode", "in_process", "out_of_process"}},
		{"运行方式不能为 null", "plugins: {secrets: {mode: null}}", "headless", []string{"config.yaml", "plugins.secrets.mode", "in_process", "out_of_process"}},
		{"插件条目不能为 null", "plugins: {system: null}", "headless", []string{"config.yaml", "plugins.system", "必须是对象"}},
		{"用户插件配置必须是映射", "plugins: null", "headless", []string{"config.yaml", "plugins 必须是对象"}},
		{"HTTP 服务仅支持进程内", "plugins: {server: {mode: out_of_process}}", "headless", []string{"plugins.server.mode", "仅支持进程内"}},
		{"桌面插件仅支持进程内", "plugins: {desktop: {mode: out_of_process}}", "desktop", []string{"plugins.desktop.mode", "仅支持进程内"}},
		{"数据目录由应用入口传入", "plugins: {storage: {dataDir: /another-data-dir}}", "headless", []string{"config.yaml", "plugins.storage.dataDir", "由应用入口传入"}},
		{"用户配置改写插件列表", "plugins: [{id: server}]", "headless", []string{"解析用户配置"}},
		{"用户配置包含第二份 YAML 文档", "plugins: {}\n---\nplugins: {}", "headless", []string{"解析用户配置"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			dir := testpath.TempDir(t)
			if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, *consolePath, "serve", "--profile", tc.profile, "--data-dir", dir)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Errorf("应以状态码 1 退出，实际为 %v：%s", err, output)
			}
			for _, message := range tc.want {
				if !strings.Contains(string(output), message) {
					t.Errorf("应提示 %q，实际为 %s", message, output)
				}
			}
			if addressLine.Match(output) {
				t.Errorf("配置错误时关键插件不能监听：%s", output)
			}
		})
	}
}

func consoleCommand(ctx context.Context, t *testing.T, binary string, args ...string) (*exec.Cmd, context.CancelFunc) {
	t.Helper()
	lifetime, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	return exec.CommandContext(lifetime, binary, args...), stop
}

type consoleProcess struct {
	exited  chan struct{}
	waitErr error
	logPath string
}

func launchConsole(t *testing.T, cmd *exec.Cmd, stop context.CancelFunc) *consoleProcess {
	t.Helper()
	log, err := os.Create(filepath.Join(t.TempDir(), "console.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Error(err)
		}
		if t.Failed() {
			t.Log(readConsoleLog(t, log.Name()))
		}
	})
	cmd.Stdout, cmd.Stderr = log, log
	if err := startConsole(cmd); err != nil {
		t.Fatal(err)
	}
	process := &consoleProcess{exited: make(chan struct{}), logPath: log.Name()}
	go func() {
		process.waitErr = cmd.Wait()
		close(process.exited)
	}()
	t.Cleanup(func() {
		stop()
		<-process.exited
	})
	return process
}

func TestConsoleRejectsInvalidProfile(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd, stop := consoleCommand(ctx, t, *consolePath, "serve", "--profile", "unknown", "--data-dir", t.TempDir())
	process := launchConsole(t, cmd, stop)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	_, err := waitForConsoleReady(t, ctx, process, client)
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(err.Error(), "0x00000001") ||
		!strings.Contains(err.Error(), `读取组合 \"unknown\"`) {
		t.Fatalf("未知组合应记录退出码和控制台输出，实际为 %v", err)
	}
}

func waitForConsoleReady(t *testing.T, ctx context.Context, process *consoleProcess, client *http.Client) (string, error) {
	t.Helper()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		log := readConsoleLog(t, process.logPath)
		match := addressLine.FindStringSubmatch(log)
		if len(match) > 0 {
			url := "http://" + match[1]
			for _, path := range []string{"/healthz", "/readyz"} {
				status, body, err := request(ctx, client, http.MethodGet, url+path)
				if err != nil || status != http.StatusOK {
					lastErr = fmt.Errorf("%s 返回 HTTP 状态 %d，错误 %v", path, status, err)
					break
				}
				if len(body) != 0 {
					return "", fmt.Errorf("%s 返回了额外内容：%q", path, body)
				}
				lastErr = nil
			}
			if lastErr == nil {
				if strings.Contains(log, "msg=插件已启动 plugin_id=secrets") {
					return url, nil
				}
				lastErr = errors.New("headless 组合中的 secrets 尚未启动")
			}
		}
		select {
		case <-process.exited:
			output := readConsoleLog(t, process.logPath)
			var exit *exec.ExitError
			if errors.As(process.waitErr, &exit) {
				return "", fmt.Errorf("控制台版在就绪前退出，退出码 0x%08X，控制台输出 %q: %w", uint32(exit.ExitCode()), output, exit)
			}
			if process.waitErr != nil {
				return "", fmt.Errorf("等待控制台版退出失败，控制台输出 %q: %w", output, process.waitErr)
			}
			return "", fmt.Errorf("控制台版在就绪前退出，退出码 0x00000000，控制台输出 %q", output)
		case <-ctx.Done():
			return "", fmt.Errorf("等待控制台版就绪超时，最后一次请求结果为 %v，控制台输出 %q: %w", lastErr, log, ctx.Err())
		case <-ticker.C:
		}
	}
}

func request(ctx context.Context, client *http.Client, method, url string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, errors.Join(err, resp.Body.Close())
}

func readConsoleLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
