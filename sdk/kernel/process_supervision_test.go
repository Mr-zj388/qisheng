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
)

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
