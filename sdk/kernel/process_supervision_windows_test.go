package kernel_test

import (
	"context"
	"flag"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/internal/childrace"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"golang.org/x/sys/windows"
)

func TestProcessPluginParentTaskkillLeavesNoOrphans(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	parent := exec.Command(exe, "-test.run=^TestProcessPluginJobParent$", "--", "qisheng-test-job-parent", dir)
	parent.Env = append(parent.Environ(), childrace.Env(t)...)
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	})
	independent := openJobTestProcess(t, waitForProcessFile(t, filepath.Join(dir, "independent.ready")))
	grandchild := openJobTestProcess(t, waitForProcessFile(t, filepath.Join(dir, "grandchild.ready")))
	plugin := openJobTestProcess(t, waitForProcessFile(t, filepath.Join(dir, "plugin.pid")))

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "taskkill.exe", "/F", "/PID", strconv.Itoa(parent.Process.Pid)).CombinedOutput(); err != nil {
		t.Fatalf("强杀宿主失败: %v，%s", err, output)
	}
	for name, process := range map[string]windows.Handle{"插件": plugin, "孙进程": grandchild} {
		if state, err := windows.WaitForSingleObject(process, 2000); err != nil || state != windows.WAIT_OBJECT_0 {
			t.Errorf("宿主被强杀后%s仍未退出，状态 %d，错误 %v", name, state, err)
		}
	}
	if state, err := windows.WaitForSingleObject(independent, 0); err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		t.Errorf("独立程序受插件 Job 影响，状态 %d，错误 %v", state, err)
	}
}

func openJobTestProcess(t *testing.T, ready string) windows.Handle {
	t.Helper()
	value, _, _ := strings.Cut(ready, "\n")
	pid, err := strconv.ParseUint(value, 10, 32)
	if err != nil || pid == 0 {
		t.Fatalf("无效的测试 PID %q", value)
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = windows.TerminateProcess(handle, 1)
		_, _ = windows.WaitForSingleObject(handle, 2000)
		_ = windows.CloseHandle(handle)
	})
	return handle
}

func TestProcessPluginJobParent(t *testing.T) {
	args := flag.Args()
	if len(args) != 2 || args[0] != "qisheng-test-job-parent" {
		return
	}
	dir := args[1]
	const id = "processprobe"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// 使用外层测试的 GORACE，宿主被 taskkill 后仍由外层检查整棵树的报告。
	command := kernel.ProcessCommand{Path: exe, Args: []string{
		"-test.run=^TestProcessPluginHelper$", "--", "qisheng-test-plugin", id, filepath.Join(dir, "grandchild"),
	}}
	independent := exec.Command(command.Path, "-test.run=^TestProcessPluginPipeHolder$", "--", "qisheng-test-pipe-holder", filepath.Join(dir, "independent"))
	if err := independent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = independent.Process.Kill(); _ = independent.Wait() }()
	observer := testPlugin{id: "observer", dependencies: []string{probeService}, start: func(ctx context.Context, host sdk.Host) error {
		conn, err := host.Dependency(probeService)
		if err != nil {
			return err
		}
		resp, err := testv1.NewProbeServiceClient(conn).Exchange(ctx, &testv1.ExchangeRequest{Action: "pid"})
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, "plugin.pid"), resp.GetPayload(), 0o600)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := kernel.Run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), []sdk.Plugin{processTestPlugin(id), observer}, kernel.Options{
		DataDir: dir, CriticalPluginIDs: []string{id, "observer"}, OutOfProcess: map[string]kernel.ProcessCommand{id: command},
	}); err != nil {
		t.Fatal(err)
	}
}
