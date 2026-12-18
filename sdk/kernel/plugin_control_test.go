package kernel_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/metadata"
)

const pluginControlService = "kernel.v1.PluginControlService"
const disabled = kernelv1.PluginState_PLUGIN_STATE_DISABLED

func TestPluginControlProtectsCriticalAndSystemPlugins(t *testing.T) {
	var reader kernelv1.PluginServiceClient
	var caller sdk.Host
	server := testPlugin{id: "server", setRequester: true, dependencies: []string{pluginControlService}, start: func(_ context.Context, host sdk.Host) error {
		caller = host
		return nil
	}}
	system := testPlugin{id: "system", start: func(context.Context, sdk.Host) error { return nil }}
	dir := t.TempDir()
	writePluginStateFile(t, dir, `{"server":false,"system":false}`)
	var logs bytes.Buffer
	options := plugintest.Options{DataDir: dir, CriticalPluginIDs: []string{"server"}, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	if err := plugintest.Start(t, options, server, system, pluginObserver(&reader)); err != nil {
		t.Fatal(err)
	}
	client := pluginControlClient(t, caller)
	ctx := userRequest(t.Context(), caller)
	list := supervisionList(t, reader)
	for _, id := range []string{"server", "system"} {
		if !strings.Contains(logs.String(), "忽略受保护插件的历史停用状态 plugin_id="+id) {
			t.Fatalf("缺少受保护插件 %q 的历史状态告警：%s", id, &logs)
		}
		_, err := client.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: id})
		assertControlError(t, err, "PLUGIN_PROTECTED")
		item := assertPluginState(t, list, id, running)
		if !item.GetProtected() || item.GetCritical() != (id == "server") {
			t.Fatalf("受保护和关键标记错误：%v", item)
		}
		assertPluginState(t, supervisionList(t, reader), id, running)
	}
}

func TestPluginControlRejectsDisablingRequiredUpstreamOfProtectedPlugin(t *testing.T) {
	for _, tc := range []struct {
		id          string
		criticalIDs []string
	}{
		{id: "criticalchild", criticalIDs: []string{"criticalchild"}},
		{id: "system"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			var reader kernelv1.PluginServiceClient
			var caller sdk.Host
			provider := probeProvider()
			middle := testPlugin{id: "middle", dependencies: []string{probeService}, provides: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
				testv1.RegisterTargetServiceServer(host, target{})
				return nil
			}}
			protected := testPlugin{id: tc.id, dependencies: []string{targetService}, start: func(context.Context, sdk.Host) error { return nil }}
			dataDir := t.TempDir()
			options := plugintest.Options{DataDir: dataDir, CriticalPluginIDs: tc.criticalIDs}
			if err := plugintest.Start(t, options, provider, middle, protected, controlCaller("server", &caller), pluginObserver(&reader)); err != nil {
				t.Fatal(err)
			}
			rootID := provider.id
			client := pluginControlClient(t, caller)
			_, err := client.PreviewDisablePlugin(t.Context(), &kernelv1.PreviewDisablePluginRequest{PluginId: rootID})
			assertControlError(t, err, "PLUGIN_PROTECTED")
			ctx := userRequest(t.Context(), caller)
			_, err = client.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: rootID})
			assertControlError(t, err, "PLUGIN_PROTECTED")
			if !strings.Contains(err.Error(), tc.id) {
				t.Fatalf("停用错误应指出受保护的下游插件：%v", err)
			}
			list := supervisionList(t, reader)
			for _, id := range []string{rootID, middle.id, tc.id} {
				assertPluginState(t, list, id, running)
			}
			if _, err := os.Stat(filepath.Join(dataDir, "state", "plugins.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("拒绝停用后不应写入启停状态：%v", err)
			}
		})
	}
}

func TestPluginControlRestoresRequiredDependentsAfterKernelRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		configPath := filepath.Join(dir, "config.yaml")
		config := []byte("# 用户手写配置\nplugins: {}\n")
		if err := os.WriteFile(configPath, config, 0o600); err != nil {
			t.Fatal(err)
		}
		var reader kernelv1.PluginServiceClient
		var caller sdk.Host
		var stopped []string
		server := controlCaller("server", &caller)
		provider := testPlugin{id: "provider", provides: []string{probeService, extensionService}, start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeServiceServer(host, probe{})
			testv1.RegisterProbeExtensionServiceServer(host, extension{id: "provider"})
			host.Defer(func() error { stopped = append(stopped, "provider"); return nil })
			return nil
		}}
		consumer := testPlugin{id: "consumer", dependencies: []string{probeService}, provides: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterTargetServiceServer(host, target{})
			host.Defer(func() error { stopped = append(stopped, "consumer"); return nil })
			return nil
		}}
		leaf := testPlugin{id: "leaf", dependencies: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
			host.Defer(func() error { stopped = append(stopped, "leaf"); return nil })
			return nil
		}}
		separate := leaf
		separate.id = "separate"
		separate.start = func(context.Context, sdk.Host) error { return nil }
		optional := testPlugin{id: "optional", optionalDependencies: []string{probeService}, start: func(context.Context, sdk.Host) error { return nil }}
		extensionUser := testPlugin{id: "extensionuser", dependencies: []string{extensionService}, start: optional.start}
		plugins := []sdk.Plugin{leaf, separate, consumer, optional, extensionUser, provider, server, pluginObserver(&reader)}
		options := plugintest.Options{DataDir: dir, CriticalPluginIDs: []string{"server"}}
		stop, err := plugintest.Launch(t, options, plugins...)
		if err != nil {
			t.Fatal(err)
		}
		defer stopForTest(t, stop)
		client := pluginControlClient(t, caller)
		ctx := userRequest(t.Context(), caller)
		if _, err := client.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: "separate"}); err != nil {
			t.Fatal(err)
		}
		preview, err := client.PreviewDisablePlugin(t.Context(), &kernelv1.PreviewDisablePluginRequest{PluginId: "provider"})
		if err != nil || !slices.Equal(preview.GetAffectedPluginIds(), []string{"leaf", "consumer"}) {
			t.Fatalf("停用预检应列出必需下游及卸载顺序：%v，%v", preview, err)
		}
		if _, err := client.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: "provider"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if !slices.Equal(stopped, []string{"leaf", "consumer", "provider"}) {
			t.Fatalf("停用未按依赖逆序卸载：%v", stopped)
		}
		before := supervisionList(t, reader)
		assertPluginState(t, before, "provider", disabled)
		assertPluginState(t, before, "leaf", waiting)
		assertPluginState(t, before, "consumer", waiting)
		assertHistory(t, assertPluginState(t, before, "optional", running).GetStateChanges(), waiting, loading, running)
		assertHistory(t, assertPluginState(t, before, "extensionuser", running).GetStateChanges(), waiting, loading, running)
		assertReadiness(t, reader, true)
		stopForTest(t, stop)
		time.Sleep(time.Second)

		if err := plugintest.Start(t, options, plugins...); err != nil {
			t.Fatal(err)
		}
		after := supervisionList(t, reader)
		assertHistory(t, assertPluginState(t, after, "provider", disabled).GetStateChanges(), disabled)
		assertPluginState(t, after, "separate", disabled)
		assertPluginState(t, after, "leaf", waiting)
		if !after.GetKernelStartedAt().AsTime().After(before.GetKernelStartedAt().AsTime()) {
			t.Fatal("内核重启应更新启动基准时间")
		}
		client = pluginControlClient(t, caller)
		if _, err := client.EnablePlugin(userRequest(t.Context(), caller), &kernelv1.EnablePluginRequest{PluginId: "provider"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		after = supervisionList(t, reader)
		for _, id := range []string{"provider", "leaf", "consumer", "optional", "extensionuser"} {
			assertPluginState(t, after, id, running)
		}
		assertPluginState(t, after, "separate", disabled)
		if got, err := os.ReadFile(configPath); err != nil || !bytes.Equal(got, config) {
			t.Fatalf("用户配置发生变化：%s，%v", got, err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "state", "plugins.json")); err != nil || string(got) != "{\"provider\":true,\"separate\":false}\n" {
			t.Fatalf("持久化启停状态错误：%s，%v", got, err)
		}
	})
}

func TestPluginControlRequiresServerUserForEveryWrite(t *testing.T) {
	var untrusted, serverHost, undeclared sdk.Host
	server := controlCaller("server", &serverHost)
	other := controlCaller("other", &untrusted)
	observer := testPlugin{id: "undeclared", start: func(_ context.Context, host sdk.Host) error {
		undeclared = host
		return nil
	}}
	if err := plugintest.Start(t, plugintest.Options{DataDir: t.TempDir()}, server, other, observer); err != nil {
		t.Fatal(err)
	}
	_, err := undeclared.Dependency(pluginControlService)
	assertControlError(t, err, "SERVICE_DEPENDENCY_UNDECLARED")
	entry, cancel := context.WithCancel(t.Context())
	expired := userRequest(entry, serverHost)
	cancel()
	forged := metadata.NewOutgoingContext(t.Context(), metadata.Pairs(sdk.IdentityRequesterHandleKey, "invalid"))
	for _, tc := range []struct {
		name string
		ctx  context.Context
		host sdk.Host
	}{
		{"系统请求者", t.Context(), serverHost},
		{"过期句柄", context.WithoutCancel(expired), serverHost},
		{"无效句柄", forged, serverHost},
		{"其他插件登记的用户", userRequest(t.Context(), untrusted), untrusted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := pluginControlClient(t, tc.host)
			_, err := client.DisablePlugin(tc.ctx, &kernelv1.DisablePluginRequest{PluginId: "other"})
			assertControlError(t, err, "PLUGIN_CONTROL_USER_REQUIRED")
			_, err = client.EnablePlugin(tc.ctx, &kernelv1.EnablePluginRequest{PluginId: "other"})
			assertControlError(t, err, "PLUGIN_CONTROL_USER_REQUIRED")
			_, err = client.RestartPlugin(tc.ctx, &kernelv1.RestartPluginRequest{PluginId: "other"})
			assertControlError(t, err, "PLUGIN_CONTROL_USER_REQUIRED")
		})
	}
}

func TestPluginControlAcceptsServerUserForwardedThroughSystem(t *testing.T) {
	var caller sdk.Host
	var reader kernelv1.PluginServiceClient
	server := controlCaller("server", &caller)
	server.dependencies = []string{probeService}
	system := testPlugin{id: "system", provides: []string{probeService}, dependencies: []string{pluginControlService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(pluginControlService)
		if err != nil {
			return err
		}
		testv1.RegisterProbeServiceServer(host, controlProbe{client: kernelv1.NewPluginControlServiceClient(conn)})
		return nil
	}}
	optional := testPlugin{id: "optional", start: func(context.Context, sdk.Host) error { return nil }}
	if err := plugintest.Start(t, plugintest.Options{DataDir: t.TempDir()}, server, system, optional, pluginObserver(&reader)); err != nil {
		t.Fatal(err)
	}
	conn, err := caller.Dependency(probeService)
	if err != nil {
		t.Fatal(err)
	}
	probe := testv1.NewProbeServiceClient(conn)
	if _, err := probe.Exchange(userRequest(t.Context(), caller), &testv1.ExchangeRequest{}); err != nil {
		t.Fatal(err)
	}
	assertPluginState(t, supervisionList(t, reader), "optional", disabled)
}

type controlProbe struct {
	testv1.UnimplementedProbeServiceServer
	client kernelv1.PluginControlServiceClient
}

func (p controlProbe) Exchange(ctx context.Context, _ *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	_, err := p.client.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: "optional"})
	return &testv1.ExchangeResponse{}, err
}

func TestPluginControlSuspendsPendingRetryWhenDependencyIsDisabled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reader kernelv1.PluginServiceClient
		var caller sdk.Host
		trigger := make(chan struct{})
		firstStart := true
		retrying := testPlugin{id: "retrying", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
			if firstStart {
				firstStart = false
				host.Go(func(ctx context.Context) error {
					select {
					case <-trigger:
						return errors.New("测试运行故障")
					case <-ctx.Done():
						return nil
					}
				})
			}
			return nil
		}}
		exhausted := testPlugin{id: "exhausted", dependencies: []string{probeService}, start: func(context.Context, sdk.Host) error {
			return errors.New("测试启动故障")
		}}
		if err := plugintest.Start(t, plugintest.Options{DataDir: t.TempDir()}, probeProvider(), retrying, exhausted,
			controlCaller("server", &caller), pluginObserver(&reader)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		terminal := assertPluginState(t, supervisionList(t, reader), "exhausted", failed)
		if terminal.GetRestartCount() != 4 {
			t.Fatalf("测试插件尚未耗尽重试预算：%v", terminal)
		}
		close(trigger)
		synctest.Wait()
		assertPluginState(t, supervisionList(t, reader), "retrying", failed)
		client := pluginControlClient(t, caller)
		ctx := userRequest(t.Context(), caller)
		if _, err := client.DisablePlugin(ctx, &kernelv1.DisablePluginRequest{PluginId: "provider"}); err != nil {
			t.Fatal(err)
		}
		list := supervisionList(t, reader)
		assertPluginState(t, list, "retrying", waiting)
		assertPluginState(t, list, "exhausted", failed)
		beforeBackoff := time.Now()
		if _, err := client.EnablePlugin(ctx, &kernelv1.EnablePluginRequest{PluginId: "provider"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		list = supervisionList(t, reader)
		if got := assertPluginState(t, list, "provider", running).GetRestartCount(); got != 1 {
			t.Fatalf("停用后重新启用应递增实例重启次数，得到 %d", got)
		}
		assertPluginState(t, list, "retrying", running)
		if !time.Now().Equal(beforeBackoff) {
			t.Fatal("下游恢复前不应继续等待旧的退避计时")
		}
		if got := assertPluginState(t, list, "exhausted", failed).GetRestartCount(); got != terminal.GetRestartCount() {
			t.Fatalf("已耗尽重试预算的下游被重新启动：%d", got)
		}
	})
}

func TestPluginControlRestartsAfterFailureBudgetExhausted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reader kernelv1.PluginServiceClient
		var caller sdk.Host
		attempt := 0
		flaky := testPlugin{id: "flaky", start: func(context.Context, sdk.Host) error {
			attempt++
			if attempt != 7 {
				return errors.New("测试启动失败")
			}
			return nil
		}}
		if err := plugintest.Start(t, plugintest.Options{}, flaky, controlCaller("server", &caller), pluginObserver(&reader)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		before := assertPluginState(t, supervisionList(t, reader), "flaky", failed)
		if before.GetRestartCount() != 4 || !strings.Contains(before.GetStateChanges()[len(before.GetStateChanges())-1].GetReason(), "停止自动重启") {
			t.Fatalf("应在耗尽失败预算后停止重启：%v", before)
		}
		client := pluginControlClient(t, caller)
		if _, err := client.RestartPlugin(userRequest(t.Context(), caller), &kernelv1.RestartPluginRequest{PluginId: "flaky"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		assertPluginState(t, supervisionList(t, reader), "flaky", failed)
		time.Sleep(time.Second)
		synctest.Wait()
		after := assertPluginState(t, supervisionList(t, reader), "flaky", running)
		if after.GetRestartCount() != 6 {
			t.Fatalf("手动重试应恢复自动重试预算：%v", after)
		}
	})
}

func TestKernelRejectsStaticDisableOfProtectedPlugins(t *testing.T) {
	for _, options := range []kernel.Options{
		{ProfileEnabled: map[string]bool{"system": false}, UserEnabled: map[string]bool{"system": true}},
		{CriticalPluginIDs: []string{"system"}, UserEnabled: map[string]bool{"system": false}},
	} {
		options.DataDir = t.TempDir()
		writePluginStateFile(t, options.DataDir, `{"system":true}`)
		system := testPlugin{id: "system", start: func(context.Context, sdk.Host) error {
			t.Error("静态配置非法时不应启动插件")
			return nil
		}}
		stop, err := kernel.Start(t.Context(), slog.Default(), []sdk.Plugin{system}, options)
		if err == nil {
			stopForTest(t, stop)
			t.Fatal("允许了受保护插件的停用配置")
		}
		if !strings.Contains(err.Error(), "plugins.system.enabled: 受保护插件不能停用") {
			t.Fatal(err)
		}
	}
}

func controlCaller(id string, caller *sdk.Host) testPlugin {
	return testPlugin{id: id, setRequester: true, dependencies: []string{pluginControlService}, start: func(_ context.Context, host sdk.Host) error {
		*caller = host
		return nil
	}}
}

func writePluginStateFile(t *testing.T, dataDir, content string) {
	t.Helper()
	dir := filepath.Join(dataDir, "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugins.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func stopForTest(t *testing.T, stop func() error) {
	t.Helper()
	if err := stop(); err != nil {
		t.Error(err)
	}
}

func pluginControlClient(t *testing.T, host sdk.Host) kernelv1.PluginControlServiceClient {
	t.Helper()
	conn, err := host.Dependency(pluginControlService)
	if err != nil {
		t.Fatal(err)
	}
	return kernelv1.NewPluginControlServiceClient(conn)
}

func userRequest(ctx context.Context, host sdk.Host) context.Context {
	return host.WithRequester(ctx, &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
}

func assertControlError(t *testing.T, err error, code string) {
	t.Helper()
	appErr, ok := errs.FromGRPC(err)
	if !ok || appErr.Code != code {
		t.Fatalf("期望业务错误 %s，实际为 %v", code, err)
	}
}
