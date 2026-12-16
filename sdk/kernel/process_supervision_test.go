package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"go.yaml.in/yaml/v4"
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

func TestProcessPluginCrashRestartsRequiredDependentsUntilFailureLimit(t *testing.T) {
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
	middle := testPlugin{id: "middle", dependencies: []string{probeService}, provides: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
		testv1.RegisterTargetServiceServer(host, processTarget{})
		return nil
	}}
	leaf := testPlugin{id: "leaf", dependencies: []string{targetService}, start: func(context.Context, sdk.Host) error { return nil }}
	startProcessTest(t, id, kernel.Options{CriticalPluginIDs: []string{"observer", "leaf"}}, observer, middle, leaf)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	initial := supervisionList(t, reader)
	stream, err := reader.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{AfterSequence: initial.GetLastSequence()})
	if err != nil {
		t.Fatal(err)
	}
	waiting := kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES
	loading := kernelv1.PluginState_PLUGIN_STATE_LOADING
	unloading := kernelv1.PluginState_PLUGIN_STATE_UNLOADING
	for crashes, delay := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 0} {
		old := assertPluginState(t, supervisionList(t, reader), id, running)
		killTestPluginProcess(t, ctx, probeClient, old.GetPid())
		var failure *kernelv1.PluginStateChange
		var dependents []string
		for {
			update, err := stream.Recv()
			if err != nil {
				t.Fatalf("第 %d 次强杀后等待监督事件失败: %v", crashes+1, err)
			}
			change := update.GetChange()
			pluginID, state := change.GetPluginId(), change.GetState()
			switch {
			case pluginID == id && state == failed:
				failure = change
				if !strings.Contains(change.GetReason(), "退出") {
					t.Fatalf("失败状态缺少退出原因: %s", change.GetReason())
				}
				if strings.Contains(change.GetReason(), "插件 RPC 已结束") {
					t.Fatalf("强杀后的失败原因不应包含正常 RPC 调试日志: %s", change.GetReason())
				}
			case (pluginID == "leaf" || pluginID == "middle") && (state == unloading || state == waiting || state == running):
				dependents = append(dependents, pluginID+"/"+state.String())
			case pluginID == id && state == loading:
				if failure == nil || delay == 0 || !strings.Contains(change.GetReason(), fmt.Sprintf("退避 %s", delay)) ||
					change.GetChangedAt().AsTime().Sub(failure.GetChangedAt().AsTime()) < delay-100*time.Millisecond {
					t.Fatalf("第 %d 次崩溃应退避 %s，实际状态 %v", crashes+1, delay, change)
				}
			}
			if pluginID == "middle" && state == waiting && failure != nil {
				if crashes == 0 || delay == 0 {
					item := assertPluginState(t, supervisionList(t, reader), id, failed)
					if item.GetPid() != 0 {
						t.Fatalf("失败插件保留了失效 PID: %d", item.GetPid())
					}
					_, err := probeClient.Exchange(ctx, &testv1.ExchangeRequest{})
					assertRPCError(t, err, "SERVICE_UNAVAILABLE", codes.Unavailable, http.StatusServiceUnavailable, probeService)
				}
				if delay == 0 {
					break
				}
			}
			if pluginID == "leaf" && state == running {
				break
			}
		}
		want := []string{"leaf/" + unloading.String(), "leaf/" + waiting.String(), "middle/" + unloading.String(), "middle/" + waiting.String()}
		list := supervisionList(t, reader)
		if delay == 0 {
			item := assertPluginState(t, list, id, failed)
			if item.GetRestartCount() != 4 || !strings.Contains(failure.GetReason(), "10 分钟内已失败 5 次，停止自动重启") {
				t.Fatalf("第五次失败后应停止重启: %v", item)
			}
			assertPluginState(t, list, "leaf", waiting)
			assertPluginState(t, list, "middle", waiting)
		} else {
			want = append(want, "middle/"+running.String(), "leaf/"+running.String())
			item := assertPluginState(t, list, id, running)
			if item.GetPid() == 0 || item.GetRestartCount() != uint32(crashes+1) {
				t.Fatalf("插件重启状态无效: %v", item)
			}
		}
		if !slices.Equal(dependents, want) {
			t.Fatalf("必需依赖链应逆序卸载并顺序恢复，实际 %v，期望 %v", dependents, want)
		}
	}
}

func TestProcessPluginCrashKillsOnlyItsTree(t *testing.T) {
	const id, sibling = "processprobe", "processtarget"
	release := filepath.Join(t.TempDir(), "release")
	t.Cleanup(func() { releaseProcessPipeHolder(t, release) })
	command := processCommand(t, id)
	command.Args = append(command.Args, release)
	var target testv1.TargetServiceClient
	observer := testPlugin{id: "observer", dependencies: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(targetService)
		if err == nil {
			target = testv1.NewTargetServiceClient(conn)
		}
		return err
	}}
	conn, _ := startProcessTest(t, id, kernel.Options{CriticalPluginIDs: []string{"observer"}, OutOfProcess: map[string]kernel.ProcessCommand{
		id: command, sibling: processCommand(t, sibling),
	}}, processTestPlugin(sibling), observer)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ready := waitForProcessFile(t, release+".ready")
	killTestPluginProcess(t, ctx, testv1.NewProbeServiceClient(conn), 0)
	assertPipeHolderExited(t, ready)
	if response, err := target.Identify(ctx, &testv1.IdentifyRequest{}); err != nil || response.GetCallerId() != "observer" {
		t.Fatalf("兄弟插件应继续响应，实际 %v，错误 %v", response, err)
	}
}

func TestProcessPluginUnloadTimeoutKeepsSiblingRunning(t *testing.T) {
	const id, sibling = "processbudget", "processtarget"
	dir := t.TempDir()
	file := filepath.Join(dir, "cleanup-started")
	release := filepath.Join(dir, "release-pipe-holder")
	t.Cleanup(func() { releaseProcessPipeHolder(t, release) })
	var config yaml.Node
	if err := config.Encode(map[string]string{"file": file}); err != nil {
		t.Fatal(err)
	}
	command := processCommand(t, id)
	command.Args = append(command.Args, release)
	var caller sdk.Host
	server := controlCaller("server", &caller)
	server.dependencies = append(server.dependencies, pluginService, targetService)
	stop, err := kernel.Start(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil)), []sdk.Plugin{
		processTestPlugin(id), processTestPlugin(sibling), server,
	}, kernel.Options{
		DataDir: dir, CriticalPluginIDs: []string{"server", sibling}, UserConfig: map[string]yaml.Node{id: config},
		OutOfProcess: map[string]kernel.ProcessCommand{id: command, sibling: processCommand(t, sibling)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopForTest(t, stop) })
	stateConn, err := caller.Dependency(pluginService)
	if err != nil {
		t.Fatal(err)
	}
	reader := kernelv1.NewPluginServiceClient(stateConn)
	before := supervisionList(t, reader)
	assertPluginState(t, before, id, running)
	siblingPID := assertPluginState(t, before, sibling, running).GetPid()
	ready := waitForProcessFile(t, release+".ready")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	targetConn, err := caller.Dependency(targetService)
	if err != nil {
		t.Fatal(err)
	}
	control := pluginControlClient(t, caller)
	requestCtx := userRequest(ctx, caller)
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := control.DisablePlugin(requestCtx, &kernelv1.DisablePluginRequest{PluginId: id})
		done <- err
	}()
	waitForProcessFile(t, file)
	probeCtx, stopProbe := context.WithTimeout(ctx, 2*time.Second)
	defer stopProbe()
	if response, err := testv1.NewTargetServiceClient(targetConn).Identify(probeCtx, &testv1.IdentifyRequest{}); err != nil || response.GetCallerId() != "server" {
		t.Fatalf("另一插件仍在卸载时，兄弟插件应正常响应，实际 %v，错误 %v", response, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("停用进程外插件超出卸载预算")
	}
	if elapsed := time.Since(started); elapsed < 9*time.Second || elapsed > 12*time.Second {
		t.Fatalf("停用应在约 10 秒卸载预算内完成，实际 %s", elapsed)
	}
	assertPipeHolderExited(t, ready)
	if _, err := os.Stat(release + ".done"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("持有管道的孙进程应被强杀，实际 %v", err)
	}
	after := supervisionList(t, reader)
	if item := assertPluginState(t, after, id, disabled); item.GetPid() != 0 {
		t.Fatalf("超时停用后仍保留插件 PID: %d", item.GetPid())
	}
	if item := assertPluginState(t, after, sibling, running); siblingPID == 0 || item.GetPid() != siblingPID {
		t.Fatalf("兄弟插件应保持同一实例运行，原 PID %d，实际 %v", siblingPID, item)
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
