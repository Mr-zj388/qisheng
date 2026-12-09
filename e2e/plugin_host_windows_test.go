//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/testpath"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"golang.org/x/sys/windows"
)

func TestConsoleRunsBuiltinPluginsOutOfProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	dataDir := testpath.TempDir(t)
	config := "plugins:\n  storage: {mode: out_of_process}\n  models: {mode: out_of_process}\n  secrets: {mode: out_of_process}\n"
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd, stop := consoleCommand(ctx, t, *probePath, "serve", "--profile", "headless", "--data-dir", dataDir)
	process := launchConsole(t, cmd, stop)
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	origin, err := waitForConsoleReady(t, ctx, process, client)
	if err != nil {
		t.Fatal(err)
	}
	loginWithProbe(t, ctx, client, origin)
	api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
	api.waitReady(modelProvidersAPI, http.StatusOK)
	var created modelsv1.CreateProviderResponse
	api.json(http.MethodPost, modelProvidersAPI,
		`{"preset":"deepseek","apiKey":"e2e-plugin-host-test-key"}`, http.StatusCreated, &created)
	if !created.GetHasApiKey() {
		t.Fatal("模型服务未通过进程外密钥服务保存凭据")
	}

	status := readPluginHostStatus(t, ctx, dataDir)
	storagePID := pluginHostPID(status, "storage")
	modelsPID := pluginHostPID(status, "models")
	secretsPID := pluginHostPID(status, "secrets")
	if storagePID == 0 || modelsPID == 0 || secretsPID == 0 {
		t.Fatalf("状态应展示三个正在运行的进程外插件和 PID：%s", status)
	}
	storageHandle := observePluginHost(t, storagePID)
	modelsHandle := observePluginHost(t, modelsPID)
	secretsHandle := observePluginHost(t, secretsPID)
	if _, err := os.Stat(filepath.Join(dataDir, "plugins", "models", "models.db")); err != nil {
		t.Fatalf("模型服务的数据库应位于当前实例的数据目录：%v", err)
	}
	killedAt := time.Now()
	if err := windows.TerminateProcess(secretsHandle, 9); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var restartedPID uint32
	for restartedPID == 0 || restartedPID == secretsPID {
		code, _, err := request(ctx, client, http.MethodGet, origin+"/readyz")
		if err != nil || code != http.StatusOK {
			t.Fatalf("密钥插件重启期间主程序应保持就绪：HTTP %d，%v", code, err)
		}
		status = readPluginHostStatus(t, ctx, dataDir)
		restartedPID = pluginHostPID(status, "secrets")
		select {
		case <-ctx.Done():
			t.Fatalf("密钥插件未自动重启：%s", status)
		case <-ticker.C:
		}
	}
	if time.Since(killedAt) < time.Second || pluginHostPID(status, "storage") != storagePID {
		t.Fatalf("密钥插件应退避重启且存储插件维持原 PID：%s", status)
	}
	restartedHandle := observePluginHost(t, restartedPID)
	api.waitReady(modelProvidersAPI, http.StatusOK)
	var providers modelsv1.ListProvidersResponse
	api.json(http.MethodGet, modelProvidersAPI, "", http.StatusOK, &providers)
	if items := providers.GetItems(); len(items) != 1 || !items[0].GetHasApiKey() {
		t.Fatalf("恢复后应能通过 HTTP 隧道读到已保存的模型服务和密钥标记：%v", &providers)
	}
	restartedModelsHandle := observePluginHost(t, pluginHostPID(readPluginHostStatus(t, ctx, dataDir), "models"))
	t.Logf("进程外插件初始 PID storage=%d models=%d secrets=%d，secrets 重启 PID=%d", storagePID, modelsPID, secretsPID, restartedPID)

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	for _, handle := range []windows.Handle{storageHandle, modelsHandle, secretsHandle, restartedHandle, restartedModelsHandle} {
		if state, err := windows.WaitForSingleObject(handle, 5000); err != nil || state != windows.WAIT_OBJECT_0 {
			t.Errorf("主程序被强杀后插件仍未退出：退出等待结果 %d，%v", state, err)
		}
	}
}

func readPluginHostStatus(t *testing.T, ctx context.Context, dataDir string) string {
	t.Helper()
	output, err := exec.CommandContext(ctx, *probePath, "status", "--data-dir", dataDir).CombinedOutput()
	if err != nil {
		t.Fatalf("读取控制台插件状态失败：%v，%s", err, output)
	}
	return string(output)
}

var pluginHostStatusLine = regexp.MustCompile(`(?m)^  ([a-z0-9]+)\t运行中\t进程外\tPID ([0-9]+)$`)

func pluginHostPID(status, id string) uint32 {
	for _, line := range pluginHostStatusLine.FindAllStringSubmatch(status, -1) {
		if line[1] == id {
			pid, _ := strconv.ParseUint(line[2], 10, 32)
			return uint32(pid)
		}
	}
	return 0
}

func observePluginHost(t *testing.T, pid uint32) windows.Handle {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		t.Fatalf("打开插件进程 PID %d: %v", pid, err)
	}
	t.Cleanup(func() {
		if state, _ := windows.WaitForSingleObject(handle, 0); state == uint32(windows.WAIT_TIMEOUT) {
			_ = windows.TerminateProcess(handle, 1)
		}
		_ = windows.CloseHandle(handle)
	})
	return handle
}
