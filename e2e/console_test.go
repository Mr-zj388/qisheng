//go:build e2e

package e2e

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	consolePath    = flag.String("qisheng-bin", "../bin/qisheng.exe", "控制台版路径")
	consoleVersion = flag.String("qisheng-version", "0.0.0-dev", "预期版本号")
	addressLine    = regexp.MustCompile(`(?m)plugin_id=server addr=(127\.0\.0\.1:[0-9]+)\r?$`)
)

func TestConsoleCommands(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{name: "帮助", want: []string{"qisheng [command]", "serve", "version"}},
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
			for _, fragment := range tc.want {
				if !strings.Contains(string(output), fragment) {
					t.Errorf("命令输出缺少 %q：%s", fragment, output)
				}
			}
		})
	}
}

func TestConsoleServe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	logFile, err := os.Create(filepath.Join(dir, "console.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logFile.Close(); err != nil {
			t.Error(err)
		}
		if t.Failed() {
			t.Log(readConsoleLog(t, logFile.Name()))
		}
	})

	binary, err := filepath.Abs(*consolePath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "serve", "--data-dir", dataDir)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "QISHENG_PROFILE=", "QISHENG_DATA_DIR="+filepath.Join(dir, "unused"))
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := startConsole(cmd); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	exited := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() { <-exited })

	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	url := waitForConsoleReady(t, ctx, exited, client, logFile.Name())
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		t.Errorf("指定的数据目录未初始化：%v", err)
	}
	for _, probe := range []struct {
		method string
		path   string
		status int
	}{
		{http.MethodPost, "/readyz", http.StatusMethodNotAllowed},
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
	} {
		status, _, err := request(ctx, client, probe.method, url+probe.path)
		if err != nil || status != probe.status {
			t.Errorf("%s %s 返回 %d，期望 %d，错误 %v", probe.method, probe.path, status, probe.status, err)
		}
	}

	if err := interruptConsole(ctx, cmd.Process); err != nil {
		t.Fatalf("发送 Ctrl+C 失败：%v", err)
	}
	select {
	case <-exited:
		if waitErr != nil {
			t.Fatalf("Ctrl+C 后应正常退出：%v", waitErr)
		}
	case <-ctx.Done():
		t.Fatal("Ctrl+C 后进程未在限定时间内退出")
	}
	if log := readConsoleLog(t, logFile.Name()); !strings.Contains(log, "msg=插件已停止 plugin_id=server") {
		t.Errorf("退出时未确认 server 停止：%s", log)
	}
}

func TestConsoleRejectsInvalidProfile(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, *consolePath, "serve", "--profile", "unknown", "--data-dir", t.TempDir())
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(string(output), `读取组合 "unknown"`) {
		t.Fatalf("未知组合应提示原因并退出，实际为 %v：%s", err, output)
	}
}

func waitForConsoleReady(t *testing.T, ctx context.Context, exited <-chan struct{}, client *http.Client, logPath string) string {
	t.Helper()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var lastErr error
	for {
		match := addressLine.FindStringSubmatch(readConsoleLog(t, logPath))
		if len(match) > 0 {
			url := "http://" + match[1]
			for _, path := range []string{"/healthz", "/readyz"} {
				status, body, err := request(ctx, client, http.MethodGet, url+path)
				if err != nil || status != http.StatusOK {
					lastErr = fmt.Errorf("%s 返回 HTTP 状态 %d，错误 %v", path, status, err)
					break
				}
				if len(body) != 0 {
					t.Fatalf("%s 返回了额外内容：%q", path, body)
				}
				lastErr = nil
			}
			if lastErr == nil {
				return url
			}
		}
		select {
		case <-exited:
			t.Fatal("控制台版在就绪前退出")
		case <-ctx.Done():
			t.Fatalf("等待控制台版就绪超时，最后一次请求结果为 %v", lastErr)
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
