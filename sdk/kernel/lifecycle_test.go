package kernel_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	pluginService = "kernel.v1.PluginService"
	kernelService = "kernel.v1.KernelService"
	waiting       = kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES
	loading       = kernelv1.PluginState_PLUGIN_STATE_LOADING
	running       = kernelv1.PluginState_PLUGIN_STATE_RUNNING
	unloading     = kernelv1.PluginState_PLUGIN_STATE_UNLOADING
	unloaded      = kernelv1.PluginState_PLUGIN_STATE_UNLOADED
	failed        = kernelv1.PluginState_PLUGIN_STATE_FAILED
)

func TestPluginLifecycleDependenciesAndSubscription(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var client kernelv1.PluginServiceClient
		allowProvider := make(chan struct{})
		allowIndependent := make(chan struct{})
		providerEntered := make(chan struct{}, 1)
		independentEntered := make(chan struct{}, 1)
		provider := probeProvider()
		provider.start = func(ctx context.Context, host sdk.Host) error {
			providerEntered <- struct{}{}
			select {
			case <-allowProvider:
				testv1.RegisterProbeServiceServer(host, probe{})
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		independent := testPlugin{id: "independent", start: func(ctx context.Context, _ sdk.Host) error {
			independentEntered <- struct{}{}
			select {
			case <-allowIndependent:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}}
		consumer := testPlugin{id: "consumer", dependencies: []string{probeService}, start: func(ctx context.Context, host sdk.Host) error {
			conn, err := host.Dependency(probeService)
			if err != nil {
				return err
			}
			_, err = testv1.NewProbeServiceClient(conn).Exchange(ctx, &testv1.ExchangeRequest{})
			return err
		}}
		const missingService = "missing.v1.MissingService"
		missing := testPlugin{id: "missing", dependencies: []string{missingService}, start: unexpectedStart}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := runTestKernel(ctx, pluginObserver(&client), consumer, missing, provider, independent)
		synctest.Wait()
		for _, entered := range []<-chan struct{}{providerEntered, independentEntered} {
			select {
			case <-entered:
			default:
				t.Fatal("互相独立的插件应在彼此完成前都开始加载")
			}
		}
		list, err := client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
		if err != nil || len(list.GetPlugins()) != 5 {
			t.Fatalf("应列出组合中的全部插件，结果 %v，错误 %v", list, err)
		}
		consumerStatus := assertPluginState(t, list, "consumer", waiting)
		if !proto.Equal(consumerStatus.GetManifest(), consumer.Manifest()) ||
			!proto.Equal(consumerStatus.GetDependencies()[0], &kernelv1.PluginDependency{
				ServiceName: probeService, ProviderPluginIds: []string{"provider"},
			}) {
			t.Fatalf("消费者的清单或依赖不完整：%v", consumerStatus)
		}
		missingStatus := assertPluginState(t, list, "missing", waiting)
		if dep := missingStatus.GetDependencies()[0]; dep.GetServiceName() != missingService || len(dep.GetProviderPluginIds()) != 0 {
			t.Fatalf("缺失的依赖记录不符：%v", dep)
		}
		assertPluginState(t, list, "provider", loading)
		assertPluginState(t, list, "independent", loading)
		observer := assertPluginState(t, list, "observer", running)
		if got := observer.GetDependencies()[0].GetProviderPluginIds(); !slices.Equal(got, []string{"kernel"}) {
			t.Fatalf("内核服务的提供方应为 kernel，实际为 %v", got)
		}

		// 先发布变化，再订阅，验证列表与订阅之间发生的变化也能收到。
		close(allowProvider)
		synctest.Wait()
		stream, err := client.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{AfterSequence: list.GetLastSequence()})
		if err != nil {
			t.Fatal(err)
		}
		want := []struct {
			id    string
			state kernelv1.PluginState
		}{{"provider", running}, {"consumer", loading}, {"consumer", running}}
		for i, want := range want {
			event, err := stream.Recv()
			change := event.GetChange()
			if err != nil || change.GetPluginId() != want.id || change.GetState() != want.state ||
				change.GetSequence() != list.GetLastSequence()+uint64(i)+1 ||
				change.GetChangedAt() == nil || !change.GetChangedAt().IsValid() || change.GetReason() == "" {
				t.Fatalf("状态变化应为 %s %v，实际 %v，错误 %v", want.id, want.state, change, err)
			}
		}
		list, err = client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertPluginState(t, list, "independent", loading)
		assertPluginState(t, list, "missing", waiting)
		history := assertPluginState(t, list, "consumer", running).GetStateChanges()
		assertHistory(t, history, waiting, loading, running)
		close(allowIndependent)
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestRejectsInvalidLifecycleManifests(t *testing.T) {
	for _, tc := range []struct {
		name    string
		plugins []testPlugin
		want    []string
	}{
		{"普通服务冲突", []testPlugin{
			{id: "alpha", provides: []string{probeService}},
			{id: "beta", provides: []string{probeService}},
		}, []string{"重复提供", "alpha", "beta", probeService}},
		{"内核服务冲突", []testPlugin{
			{id: "alpha", provides: []string{kernelService}},
		}, []string{"重复提供", "alpha", "kernel", kernelService}},
		{"保留插件控制服务", []testPlugin{
			{id: "alpha", provides: []string{"plugin.GRPCController"}},
		}, []string{"由插件平台保留", "plugin.GRPCController"}},
		{"保留 gRPC 健康服务", []testPlugin{
			{id: "alpha", provides: []string{"grpc.health.v1.Health"}},
		}, []string{"由插件平台保留", "grpc.health.v1.Health"}},
		{"保留插件控制服务依赖", []testPlugin{
			{id: "alpha", dependencies: []string{"plugin.GRPCController"}},
		}, []string{"由插件平台保留", "plugin.GRPCController"}},
		{"依赖成环", []testPlugin{
			{id: "entry", dependencies: []string{probeService}},
			{id: "alpha", provides: []string{probeService}, dependencies: []string{targetService}},
			{id: "beta", provides: []string{targetService}, optionalDependencies: []string{probeService}},
		}, []string{"服务依赖成环", "alpha --[" + targetService + "]--> beta --[" + probeService + "]--> alpha"}},
		{"依赖自身", []testPlugin{
			{id: "alpha", provides: []string{probeService}, dependencies: []string{probeService}},
		}, []string{"服务依赖成环", "alpha --[" + probeService + "]--> alpha"}},
		{"保留 ID", []testPlugin{{id: "kernel"}}, []string{"kernel", "保留名称"}},
		{"负启动超时", []testPlugin{{id: "alpha", startupTimeoutMS: -1}}, []string{"alpha", "启动超时"}},
		{"低于默认启动超时", []testPlugin{{id: "alpha", startupTimeoutMS: 29_999}}, []string{"alpha", "启动超时"}},
		{"超过最大启动超时", []testPlugin{{id: "alpha", startupTimeoutMS: 300_001}}, []string{"alpha", "启动超时"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provided := make([]sdk.Plugin, 0, len(tc.plugins)+1)
			provided = append(provided, testPlugin{id: "unrelated", start: unexpectedStart})
			for _, p := range tc.plugins {
				p.start = unexpectedStart
				provided = append(provided, p)
			}
			err := plugintest.Start(t, plugintest.Options{}, provided...)
			for _, want := range tc.want {
				if err == nil || !strings.Contains(err.Error(), want) || errors.Is(err, errUnexpectedStart) {
					t.Fatalf("加载前应拒绝启动并提示 %q，实际错误 %v", want, err)
				}
			}
		})
	}
}

func TestKernelRejectsInvalidSecretNamePrefixes(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix string
		want   string
	}{
		{"空前缀", "", "不能为空"},
		{"缺少结尾斜杠", "providers", "以 / 结尾"},
		{"大写字母", "Providers/", "只允许小写字母"},
		{"非 ASCII 字符", "服务/", "只允许小写字母"},
		{"通配符", "providers/*/", "只允许小写字母"},
		{"空格", "providers /", "只允许小写字母"},
		{"重复前缀", "providers/", "重复"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"alpha"}}, testPlugin{
				id: "alpha", secretNamePrefixes: []string{"providers/", tc.prefix}, start: unexpectedStart,
			})
			for _, want := range []string{`插件 "alpha"`, "secret_name_prefixes[1]", tc.want} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("启动失败应提示 %q，实际错误 %v", want, err)
				}
			}
		})
	}
}

func TestKernelRejectsInvalidControlTokenPathPrefixes(t *testing.T) {
	const valid = "/api/alpha/plugins/"
	for _, tc := range []struct {
		prefix, want string
	}{
		{"", "不能为空"},
		{"/api/alpha/plugins", "以 / 结尾"},
		{"/api/beta/plugins/", "必须位于 /api/alpha/"},
		{"/api/alphabet/plugins/", "必须位于 /api/alpha/"},
		{"/api/alpha/../beta/plugins/", "必须是规范路径"},
		{"/api/alpha/plugins//", "必须是规范路径"},
		{"/api/alpha/./plugins/", "必须是规范路径"},
		{"/api/alpha/plugins/../settings/", "必须是规范路径"},
		{valid, "重复"},
	} {
		t.Run(tc.prefix, func(t *testing.T) {
			err := plugintest.Start(t, plugintest.Options{}, testPlugin{
				id: "alpha", start: unexpectedStart,
				http: &kernelv1.HTTPManifest{Enabled: true, ControlTokenPathPrefixes: []string{valid, tc.prefix}},
			})
			for _, want := range []string{`插件 "alpha"`, "control_token_path_prefixes[1]", tc.want} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("应在启动插件前拒绝清单并提示 %q，实际错误 %v", want, err)
				}
			}
		})
	}
}

func TestKernelRejectsInvalidWebContributions(t *testing.T) {
	page := &kernelv1.WebPage{Route: "/alpha/plugins", ExportName: "PluginsPage"}
	item := &kernelv1.WebPage{Route: "/alpha/items/:itemId", ExportName: "ItemPage"}
	slug := &kernelv1.WebPage{Route: "/alpha/items/:slug", ExportName: "SlugPage"}
	repeatedParam := &kernelv1.WebPage{Route: "/alpha/:id/items/:id", ExportName: "ItemPage"}
	for _, tc := range []struct {
		name string
		web  *kernelv1.WebManifest
		want string
	}{
		{"跨插件入口", &kernelv1.WebManifest{Entry: "/plugins/beta/index.js"}, "本插件的 JavaScript 资源"},
		{"跨插件页面", &kernelv1.WebManifest{Pages: []*kernelv1.WebPage{{Route: "/alpha/../settings", ExportName: "SettingsPage"}}}, "必须位于 /alpha 下"},
		{"页面没有导出", &kernelv1.WebManifest{Pages: []*kernelv1.WebPage{{Route: page.GetRoute()}}}, "有效的命名导出"},
		{"路由重复", &kernelv1.WebManifest{Pages: []*kernelv1.WebPage{page, page}}, "路径 \"/alpha/plugins\" 重复"},
		{"路由只差参数名", &kernelv1.WebManifest{Pages: []*kernelv1.WebPage{item, slug}}, `路径 "/alpha/items/:slug" 重复，与 "/alpha/items/:itemId" 匹配相同的地址`},
		{"同一路由内参数重名", &kernelv1.WebManifest{Pages: []*kernelv1.WebPage{repeatedParam}}, `页面 "/alpha/:id/items/:id" 的参数名 "id" 重复`},
		{"导航指向未声明的页面", &kernelv1.WebManifest{Navigation: []*kernelv1.WebNavigationItem{{Route: page.GetRoute(), Label: "插件"}}}, "唯一的已声明页面"},
		{"导航指向带参数的页面", &kernelv1.WebManifest{Pages: []*kernelv1.WebPage{item}, Navigation: []*kernelv1.WebNavigationItem{{Route: item.GetRoute(), Label: "详情"}}}, "不能指向带参数的页面"},
		{"设置分区没有名称", &kernelv1.WebManifest{Settings: []*kernelv1.WebSettingsSection{{Id: "theme", ExportName: "ThemeSection"}}}, "设置分区"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := plugintest.Start(t, plugintest.Options{}, testPlugin{id: "alpha", web: tc.web, start: unexpectedStart})
			if err == nil || !strings.Contains(err.Error(), tc.want) || errors.Is(err, errUnexpectedStart) {
				t.Fatalf("应在启动插件前拒绝无效贡献并提示 %q，实际为 %v", tc.want, err)
			}
		})
	}
}

func TestKernelRejectsInvalidWebRouteParameters(t *testing.T) {
	for _, segment := range []string{":", ":42id", ":item_id", ":item-id", ":项目", ":itemId?", ":itemId.json", "item:id"} {
		t.Run(segment, func(t *testing.T) {
			route := "/alpha/items/" + segment
			web := &kernelv1.WebManifest{Pages: []*kernelv1.WebPage{{Route: route, ExportName: "ItemPage"}}}
			err := plugintest.Start(t, plugintest.Options{}, testPlugin{id: "alpha", web: web, start: unexpectedStart})
			if err == nil || !strings.Contains(err.Error(), route) || !strings.Contains(err.Error(), "参数段") || errors.Is(err, errUnexpectedStart) {
				t.Fatalf("应在启动插件前拒绝参数段 %q 并说明原因，实际为 %v", segment, err)
			}
		})
	}
}

func TestStartupTimeoutLeavesOtherPluginsRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var client kernelv1.PluginServiceClient
		allowLateStart := make(chan struct{})
		releaseLateStart := sync.OnceFunc(func() { close(allowLateStart) })
		defer releaseLateStart()
		defaultTimeout := probeProvider()
		attempts := 0
		defaultTimeout.start = func(_ context.Context, host sdk.Host) error {
			attempts++
			if attempts == 1 {
				// 模拟超过时限才完成的初始化，尝试登记服务并返回成功。
				<-allowLateStart
			}
			testv1.RegisterProbeServiceServer(host, probe{})
			return nil
		}
		maxTimeout := testPlugin{id: "slow", startupTimeoutMS: 300_000, start: func(ctx context.Context, _ sdk.Host) error {
			<-ctx.Done()
			return ctx.Err()
		}}
		dependent := testPlugin{id: "dependent", dependencies: []string{probeService}, start: func(context.Context, sdk.Host) error { return nil }}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := runTestKernel(ctx, dependent, pluginObserver(&client), defaultTimeout, maxTimeout)
		synctest.Wait()
		for _, check := range []struct {
			advance time.Duration
			first   kernelv1.PluginState
			second  kernelv1.PluginState
		}{
			{29 * time.Second, loading, loading},
			{time.Second, failed, loading},
			{269 * time.Second, failed, loading},
			{time.Second, failed, failed},
		} {
			time.Sleep(check.advance)
			synctest.Wait()
			list, err := client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
			if err != nil {
				t.Fatal(err)
			}
			assertPluginState(t, list, "observer", running)
			assertPluginState(t, list, "dependent", waiting)
			first := assertPluginState(t, list, "provider", check.first)
			second := assertPluginState(t, list, "slow", check.second)
			for _, p := range []*kernelv1.PluginStatus{first, second} {
				if p.GetState() != failed {
					continue
				}
				history := p.GetStateChanges()
				assertHistory(t, history, waiting, loading, failed)
				timeout := 30 * time.Second
				if p == second {
					timeout = 5 * time.Minute
				}
				elapsed := history[2].GetChangedAt().AsTime().Sub(history[1].GetChangedAt().AsTime())
				if elapsed != timeout || !strings.Contains(history[2].GetReason(), "启动超时") {
					t.Fatalf("应记录 %s 的超时和原因 %v", timeout, history[2])
				}
			}
		}
		releaseLateStart()
		synctest.Wait()
		list, err := client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		assertPluginState(t, list, "dependent", running)
		first := assertPluginState(t, list, "provider", running)
		assertHistory(t, first.GetStateChanges(), waiting, loading, failed, loading, running)
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("启动超时应隔离在单个插件：%v", err)
		}
	})
}

func TestShutdownTimeoutContinues(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		finishCleanup := make(chan struct{})
		defer close(finishCleanup)
		consumerStopping := make(chan time.Time, 1)
		providerStopped := make(chan time.Time, 1)
		provider := probeProvider()
		provider.start = func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeServiceServer(host, probe{})
			host.Defer(func() error { providerStopped <- time.Now(); return nil })
			return nil
		}
		consumer := testPlugin{id: "consumer", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
			host.Defer(func() error {
				consumerStopping <- time.Now()
				<-finishCleanup
				return nil
			})
			return nil
		}}
		stop, err := kernel.Start(t.Context(), logger, []sdk.Plugin{consumer, provider}, kernel.Options{})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- stop() }()
		started := <-consumerStopping
		time.Sleep(9 * time.Second)
		synctest.Wait()
		select {
		case <-providerStopped:
			t.Fatal("依赖方卸载超时前不应停止提供方")
		default:
		}
		if elapsed := (<-providerStopped).Sub(started); elapsed != 10*time.Second {
			t.Errorf("应在等待依赖方卸载满 10 秒后停止提供方，实际等待 %s", elapsed)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "插件卸载超时，继续关停") ||
			!strings.Contains(out, "plugin_id=consumer timeout=10s") {
			t.Errorf("缺少标明超时插件的卸载警告：%s", out)
		}
	})
}

func TestStopKernelAuthorizationAndOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var client kernelv1.PluginServiceClient
		var stopClient kernelv1.KernelServiceClient
		var order []string
		allowCleanup := make(chan struct{})
		allowProviderCleanup := make(chan struct{})
		releaseCleanup := sync.OnceFunc(func() { close(allowCleanup) })
		releaseProviderCleanup := sync.OnceFunc(func() { close(allowProviderCleanup) })
		defer releaseCleanup()
		defer releaseProviderCleanup()
		observer := pluginObserver(&client)
		observerStart := observer.start
		observer.dependencies = append(observer.dependencies, kernelService)
		observer.start = func(ctx context.Context, host sdk.Host) error {
			conn, err := host.Dependency(kernelService)
			if err != nil {
				return err
			}
			stopClient = kernelv1.NewKernelServiceClient(conn)
			return observerStart(ctx, host)
		}
		provider := probeProvider()
		provider.start = func(_ context.Context, host sdk.Host) error {
			for _, name := range []string{pluginService, kernelService} {
				if _, err := host.Dependency(name); status.Code(err) != codes.PermissionDenied {
					return errors.New("未声明依赖的插件可以取得内核服务：" + name)
				}
			}
			testv1.RegisterProbeServiceServer(host, probe{})
			host.Defer(func() error {
				<-allowProviderCleanup
				order = append(order, "provider")
				return nil
			})
			return nil
		}
		consumer := testPlugin{id: "consumer", optionalDependencies: []string{probeService},
			start: func(_ context.Context, host sdk.Host) error {
				host.Defer(func() error {
					<-allowCleanup
					order = append(order, "consumer")
					return nil
				})
				return nil
			}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := runTestKernel(ctx, observer, consumer, provider)
		synctest.Wait()
		list, err := client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		stream, err := client.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{AfterSequence: list.GetLastSequence()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stopClient.StopKernel(ctx, &kernelv1.StopKernelRequest{}); err != nil {
			t.Fatalf("应先确认 StopKernel 请求：%v", err)
		}
		event, err := stream.Recv()
		if change := event.GetChange(); err != nil || change.GetPluginId() != "consumer" || change.GetState() != unloading ||
			!strings.Contains(change.GetReason(), "StopKernel") {
			t.Fatalf("关停应先卸载依赖方：%v，错误 %v", change, err)
		}
		releaseCleanup()
		event, err = stream.Recv()
		if err != nil || event.GetChange().GetPluginId() != "consumer" || event.GetChange().GetState() != unloaded {
			t.Fatalf("订阅应报告依赖方已卸载：%v，错误 %v", event, err)
		}
		releaseProviderCleanup()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(order, []string{"consumer", "provider"}) {
			t.Errorf("StopKernel 应按依赖逆序清理：%v", order)
		}
	})
}

var errUnexpectedStart = errors.New("不应启动的插件进入了 Start")

func unexpectedStart(context.Context, sdk.Host) error {
	return errUnexpectedStart
}

func pluginObserver(client *kernelv1.PluginServiceClient) testPlugin {
	return testPlugin{id: "observer", dependencies: []string{pluginService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(pluginService)
		if err == nil {
			*client = kernelv1.NewPluginServiceClient(conn)
		}
		return err
	}}
}

func runTestKernel(ctx context.Context, plugins ...sdk.Plugin) <-chan error {
	done := make(chan error, 1)
	go func() {
		done <- kernel.Run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), plugins, kernel.Options{})
	}()
	return done
}

func assertPluginState(t *testing.T, list *kernelv1.ListPluginsResponse, id string, state kernelv1.PluginState) *kernelv1.PluginStatus {
	t.Helper()
	for _, plugin := range list.GetPlugins() {
		if plugin.GetManifest().GetId() == id {
			if plugin.GetState() != state {
				t.Fatalf("插件 %s 的状态为 %v，期望 %v", id, plugin.GetState(), state)
			}
			return plugin
		}
	}
	t.Fatalf("未找到插件 %s", id)
	return nil
}

func assertHistory(t *testing.T, changes []*kernelv1.PluginStateChange, states ...kernelv1.PluginState) {
	t.Helper()
	if len(changes) != len(states) {
		t.Fatalf("状态记录数应为 %d，实际为 %v", len(states), changes)
	}
	for i, change := range changes {
		if change.GetState() != states[i] || change.GetChangedAt() == nil || !change.GetChangedAt().IsValid() || change.GetReason() == "" {
			t.Fatalf("第 %d 个状态应为 %v，且有时间和原因，实际为 %v", i, states[i], change)
		}
		if i > 0 && (change.GetSequence() <= changes[i-1].GetSequence() ||
			change.GetChangedAt().AsTime().Before(changes[i-1].GetChangedAt().AsTime())) {
			t.Fatalf("状态记录应按变化顺序返回：%v", changes)
		}
	}
}
