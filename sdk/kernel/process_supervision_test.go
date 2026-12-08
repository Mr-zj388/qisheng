package kernel_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestProcessPluginBridgeDisconnectRestartsLiveProcess(t *testing.T) {
	const id = "processrequester"
	var reader kernelv1.PluginServiceClient
	var client testv1.ProbeServiceClient
	caller := testPlugin{id: "caller", optionalDependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(probeService)
		client = testv1.NewProbeServiceClient(conn)
		return err
	}}
	var logs processLogCapture
	stop, err := kernel.Start(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), []sdk.Plugin{
		processTestPlugin(id), processTestPlugin("processtarget"), caller, pluginObserver(&reader),
	}, kernel.Options{OutOfProcess: map[string]kernel.ProcessCommand{id: processCommand(t, id)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopForTest(t, stop) })
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	initial := supervisionList(t, reader)
	old := assertPluginState(t, initial, id, running)
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "register"}); err != nil {
		t.Fatal(err)
	}
	stream, err := reader.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{AfterSequence: initial.GetLastSequence()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "disconnect-bridge"}); err != nil &&
		status.Code(err) != codes.Canceled && status.Code(err) != codes.Unavailable {
		t.Fatal(err)
	}
	var failedBridge bool
	for {
		update, err := stream.Recv()
		if err != nil {
			t.Fatalf("回调断开后未完成监督重启: %v", err)
		}
		change := update.GetChange()
		if change.GetPluginId() != id {
			continue
		}
		if change.GetState() == failed {
			if !strings.Contains(change.GetReason(), "宿主回调通道断开") {
				t.Fatalf("失败原因应指向回调通道: %s", change.GetReason())
			}
			failedBridge = true
		}
		if change.GetState() == running {
			break
		}
	}
	restarted := assertPluginState(t, supervisionList(t, reader), id, running)
	if !failedBridge || restarted.GetPid() == old.GetPid() || restarted.GetRestartCount() != 1 {
		t.Fatalf("应回收原实例并创建新进程: %v", restarted)
	}
	waitProcessLogs(t, &logs, func(lines string) bool {
		return strings.Contains(lines, "插件实例停止，回收已保留的请求者 plugin_id="+id) &&
			strings.Contains(lines, "测试插件关闭回调后仍在运行") &&
			strings.Contains(lines, "插件已停止 plugin_id="+id)
	})
}

func TestProcessPluginStartPanicKeepsStderrTail(t *testing.T) {
	const id = "processstartpanic"
	for i := range 5 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			var reader kernelv1.PluginServiceClient
			var logs processLogCapture
			stop, err := kernel.Start(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), []sdk.Plugin{
				processTestPlugin(id), pluginObserver(&reader),
			}, kernel.Options{OutOfProcess: map[string]kernel.ProcessCommand{id: processCommand(t, id)}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stopForTest(t, stop) })
			plugin := assertPluginState(t, supervisionList(t, reader), id, failed)
			for _, change := range plugin.GetStateChanges() {
				if change.GetState() != failed {
					continue
				}
				reason := change.GetReason()
				if !strings.Contains(reason, "不可信 stderr 尾部（已截断）") || !strings.Contains(reason, "startup-panic-end") ||
					len(reason) > (16<<10)+512 || strings.ContainsAny(reason, "\x1b\r\n") || strings.Contains(reason, "startup-panic-begin") {
					t.Fatalf("启动失败缺少清洗后的有界 stderr 摘要，原因长度 %d", len(reason))
				}
				if !strings.Contains(logs.String(), "插件失败 plugin_id="+id) || !strings.Contains(logs.String(), "不可信 stderr 尾部（已截断）") {
					t.Fatal("宿主失败日志缺少启动崩溃摘要")
				}
				return
			}
			t.Fatal("缺少启动失败状态")
		})
	}
}

func TestProcessPluginCrashRestartsRequiredDependent(t *testing.T) {
	const id = "processprobe"
	var reader kernelv1.PluginServiceClient
	var probeClient testv1.ProbeServiceClient
	observer := testPlugin{id: "observer", dependencies: []string{pluginService}, optionalDependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(pluginService)
		if err != nil {
			return err
		}
		reader = kernelv1.NewPluginServiceClient(conn)
		conn, err = host.Dependency(probeService)
		if err != nil {
			return err
		}
		probeClient = testv1.NewProbeServiceClient(conn)
		return nil
	}}
	startProcessTest(t, id, kernel.Options{}, observer)
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	initial := supervisionList(t, reader)
	old := assertPluginState(t, initial, id, running)
	stream, err := reader.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{AfterSequence: initial.GetLastSequence()})
	if err != nil {
		t.Fatal(err)
	}
	killTestPluginProcess(t, ctx, probeClient, old.GetPid())

	var failedAt time.Time
	var waited bool
	for {
		update, err := stream.Recv()
		if err != nil {
			t.Fatalf("强杀后等待监督事件失败: %v", err)
		}
		change := update.GetChange()
		switch {
		case change.GetPluginId() == id && change.GetState() == failed:
			failedAt = change.GetChangedAt().AsTime()
			if !strings.Contains(change.GetReason(), "退出") {
				t.Fatalf("失败状态缺少退出原因: %s", change.GetReason())
			}
		case change.GetPluginId() == "testcaller" && change.GetState() == kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES:
			waited = true
			list := supervisionList(t, reader)
			if crash := assertPluginState(t, list, id, failed); crash.GetPid() != 0 {
				t.Fatalf("失败插件保留了失效 PID: %d", crash.GetPid())
			}
			_, err := probeClient.Exchange(ctx, &testv1.ExchangeRequest{})
			assertRPCError(t, err, "SERVICE_UNAVAILABLE", codes.Unavailable, http.StatusServiceUnavailable, probeService)
		case change.GetPluginId() == "testcaller" && change.GetState() == running:
			if failedAt.IsZero() || !waited || change.GetChangedAt().AsTime().Sub(failedAt) < time.Second {
				t.Fatalf("必需下游应等待插件经过退避后恢复，实际失败时间 %v、状态 %v", failedAt, change)
			}
			plugin := assertPluginState(t, supervisionList(t, reader), id, running)
			if plugin.GetPid() == 0 || plugin.GetRestartCount() != 1 {
				t.Fatalf("插件重启状态无效: %v", plugin)
			}
			return
		}
	}
}

func TestProcessPluginCrashStopsKernel(t *testing.T) {
	const id = "processprobe"
	ready := make(chan testv1.ProbeServiceClient, 1)
	consumer := testPlugin{id: "consumer", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(probeService)
		if err == nil {
			ready <- testv1.NewProbeServiceClient(conn)
		}
		return err
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	command := processCommand(t, id)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		done <- kernel.Run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), []sdk.Plugin{processTestPlugin(id), consumer}, kernel.Options{
			OutOfProcess: map[string]kernel.ProcessCommand{id: command}, StopOnRuntimeFailurePluginIDs: []string{id},
		})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil && !t.Failed() {
			t.Error(err)
		}
	})
	var client testv1.ProbeServiceClient
	select {
	case client = <-ready:
	case err := <-done:
		t.Fatalf("内核过早退出: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	killTestPluginProcess(t, ctx, client, 0)
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "整体关停") || !strings.Contains(err.Error(), "退出") {
			t.Fatalf("运行故障应带退出原因关停内核: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("强杀插件后内核没有及时整体关停")
	}
}

func killTestPluginProcess(t *testing.T, ctx context.Context, client testv1.ProbeServiceClient, expectedPID uint32) {
	t.Helper()
	response, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "pid"})
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(string(response.GetPayload()))
	if err != nil || pid <= 0 || pid == os.Getpid() || (expectedPID != 0 && uint32(pid) != expectedPID) {
		t.Fatalf("无效的测试插件 PID: %q，内核报告 %d", response.GetPayload(), expectedPID)
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Release() }()
	if err := process.Kill(); err != nil {
		t.Fatal(err)
	}
}
