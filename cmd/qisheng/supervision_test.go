package main

import (
	"context"
	"errors"
	"flag"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
)

const (
	supervisionTestMode = "QISHENG_TEST_SUPERVISION"
	testStartupFailure  = "测试插件启动故障"
)

// 子进程复用控制台入口。探针插件和测试组合只存在于测试二进制。
func TestConsoleSupervision(t *testing.T) {
	if mode := os.Getenv(supervisionTestMode); mode != "" {
		criticalID, critical := strings.CutPrefix(mode, "critical-")
		load := profiles.Load
		if !critical {
			load = func(string) ([]profiles.Plugin, error) {
				return []profiles.Plugin{
					{ID: "storage", Critical: true}, {ID: "auth", Critical: true},
					{ID: "server", Critical: true}, {ID: "probe", Critical: mode != "optional"},
				}, nil
			}
		}
		root := newRootCommand(load, func(dataDir string, instance *datadir.Instance) []sdk.Plugin {
			plugins := builtinPlugins(dataDir, instance)
			if !critical {
				return append(plugins, startupProbe{
					manifest: &kernelv1.Manifest{Id: "probe", DisplayName: "测试探针"},
					gated:    mode == "gated",
				})
			}
			for i, plugin := range plugins {
				manifest := plugin.Manifest()
				if manifest.GetId() == criticalID {
					plugins[i] = startupProbe{manifest: manifest}
				}
			}
			return plugins
		})
		root.SetArgs(flag.Args())
		os.Exit(runConsole(root))
	}

	for _, id := range []string{"server", "storage", "auth", "shell"} {
		t.Run("关键插件 "+id+" 失败", func(t *testing.T) {
			cmd, cancel := supervisionCommand(t, "critical-"+id)
			defer cancel()
			_, err := cmd.Output()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
				!strings.Contains(string(exit.Stderr), "关键插件 "+id+" 启动失败: "+testStartupFailure) {
				t.Fatalf("应在标准错误说明关键插件的失败原因并以状态码 1 退出，实际为 %v", err)
			}
		})
	}
	t.Run("非关键插件失败后仍可服务", func(t *testing.T) {
		testConsoleReadiness(t, "optional")
	})
	t.Run("等待关键插件后变为就绪", func(t *testing.T) {
		testConsoleReadiness(t, "gated")
	})
}

func supervisionCommand(t *testing.T, mode string) (*exec.Cmd, context.CancelFunc) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestConsoleSupervision$", "--", "serve", "--profile", "headless", "--data-dir", testpath.TempDir(t))
	cmd.Env = append(cmd.Environ(), supervisionTestMode+"="+mode)
	return cmd, cancel
}

func testConsoleReadiness(t *testing.T, mode string) {
	t.Helper()
	cmd, cancel := supervisionCommand(t, mode)
	defer cancel()
	logFile, err := os.Create(filepath.Join(t.TempDir(), "console.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := logFile.Close(); err != nil {
			t.Error(err)
		}
	}()
	cmd.Stderr = logFile
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			log, err := os.ReadFile(logFile.Name())
			t.Logf("子进程标准错误为 %s，读取错误 %v", log, err)
		}
	}()

	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	address := regexp.MustCompile(`plugin_id=server addr=(127\.0\.0\.1:[0-9]+)`)
	var url string
	waitForConsoleProbe(t, func() bool {
		log, err := os.ReadFile(logFile.Name())
		if err != nil {
			t.Fatal(err)
		}
		if mode == "optional" && !strings.Contains(string(log), testStartupFailure) {
			return false
		}
		match := address.FindSubmatch(log)
		if len(match) == 0 {
			return false
		}
		url = "http://" + string(match[1]) + "/readyz"
		return true
	})

	probe := func(want int) bool {
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		if err := errors.Join(readErr, resp.Body.Close()); err != nil || len(body) != 0 {
			t.Fatalf("就绪检查应返回空响应体，实际为 %q，错误 %v", body, err)
		}
		return resp.StatusCode == want
	}

	if mode == "gated" {
		if !probe(http.StatusServiceUnavailable) {
			t.Fatal("关键插件仍在启动时应返回 503")
		}
		if _, err := io.WriteString(input, "1"); err != nil {
			t.Fatal(err)
		}
	}
	waitForConsoleProbe(t, func() bool { return probe(http.StatusOK) })
}

func waitForConsoleProbe(t *testing.T, ready func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("等待控制台探针超时")
		case <-ticker.C:
		}
	}
}

type startupProbe struct {
	manifest *kernelv1.Manifest
	gated    bool
}

func (p startupProbe) Manifest() *kernelv1.Manifest {
	return p.manifest
}

func (p startupProbe) Start(context.Context, sdk.Host) error {
	if p.gated {
		var signal [1]byte
		_, err := io.ReadFull(os.Stdin, signal[:])
		return err
	}
	return errors.New(testStartupFailure)
}
