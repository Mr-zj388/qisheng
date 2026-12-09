package plugintest

import (
	"os"
	"testing"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"golang.org/x/sys/windows"
)

func TestDoublesExecutionModeAndCleanup(t *testing.T) {
	handles := make(map[string]windows.Handle)
	t.Run("运行中的替身", func(t *testing.T) {
		dir := t.TempDir()
		caller := &serviceCaller{id: "observer", service: kernelv1.PluginService_ServiceDesc.ServiceName}
		if err := Start(t, Options{CriticalPluginIDs: []string{"storage", "secrets", "egress", caller.id}},
			WithHelper("plugintest/storage", dir),
			WithHelper("plugintest/secrets", nil),
			WithHelper("plugintest/egress", nil),
			caller,
		); err != nil {
			t.Fatal(err)
		}
		client := kernelv1.NewPluginServiceClient(caller.connection(t))
		snapshot, err := client.ListPlugins(t.Context(), &kernelv1.ListPluginsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		statuses := make(map[string]*kernelv1.PluginStatus)
		for _, plugin := range snapshot.GetPlugins() {
			statuses[plugin.GetManifest().GetId()] = plugin
		}
		for _, id := range []string{"storage", "secrets", "egress", caller.id} {
			status := statuses[id]
			if status.GetState() != kernelv1.PluginState_PLUGIN_STATE_RUNNING {
				t.Fatalf("插件 %s 未运行: %v", id, status)
			}
			if id == caller.id || os.Getenv("QISHENG_PLUGIN_MODE") != "out_of_process" {
				if status.GetExecutionMode() != kernelv1.ExecutionMode_EXECUTION_MODE_IN_PROCESS || status.GetPid() != 0 {
					t.Fatalf("插件 %s 应在测试进程内运行: %v", id, status)
				}
				continue
			}
			if status.GetExecutionMode() != kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS ||
				status.GetPid() == 0 || status.GetPid() == uint32(os.Getpid()) {
				t.Fatalf("插件 %s 应在独立进程中运行: %v", id, status)
			}
			handle, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, status.GetPid())
			if err != nil {
				t.Fatalf("打开辅助进程 %s 的句柄: %v", id, err)
			}
			handles[id] = handle
		}
	})
	// 子测试返回后已运行 Start 登记的清理；持有原进程句柄可避免 PID 重用。
	for id, handle := range handles {
		if state, err := windows.WaitForSingleObject(handle, 0); err != nil || state != windows.WAIT_OBJECT_0 {
			t.Errorf("测试结束后辅助进程 %s 仍未退出，状态 %d，错误 %v", id, state, err)
			_ = windows.TerminateProcess(handle, 1)
		}
		if err := windows.CloseHandle(handle); err != nil {
			t.Errorf("关闭辅助进程 %s 的句柄: %v", id, err)
		}
	}
}
