package kernel_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

func TestManagedFailureRestartsRequiredDependents(t *testing.T) {
	for _, failure := range []string{"panic", "返回错误"} {
		t.Run(failure, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var client kernelv1.PluginServiceClient
				var extensionHost sdk.Host
				var cleaned []string
				trigger := make(chan struct{})
				provider := probeProvider()
				provider.provides = append(provider.provides, extensionService)
				attempts := 0
				provider.start = func(_ context.Context, host sdk.Host) error {
					testv1.RegisterProbeServiceServer(host, probe{})
					testv1.RegisterProbeExtensionServiceServer(host, extension{id: "provider"})
					host.Defer(func() error { cleaned = append(cleaned, "provider"); return nil })
					attempts++
					if attempts == 1 {
						host.Go(func(ctx context.Context) error {
							select {
							case <-ctx.Done():
								return nil
							case <-trigger:
								if failure == "panic" {
									panic("测试受管任务故障")
								}
								return errors.New("测试受管任务故障")
							}
						})
					}
					return nil
				}
				consumer := testPlugin{id: "consumer", dependencies: []string{probeService}, provides: []string{targetService},
					start: func(_ context.Context, host sdk.Host) error {
						testv1.RegisterTargetServiceServer(host, target{})
						host.Defer(func() error { cleaned = append(cleaned, "consumer"); return nil })
						return nil
					}}
				leaf := testPlugin{id: "leaf", dependencies: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
					host.Defer(func() error { cleaned = append(cleaned, "leaf"); return nil })
					return nil
				}}
				optional := testPlugin{id: "optional", dependencies: []string{extensionService}, optionalDependencies: []string{probeService},
					start: func(_ context.Context, host sdk.Host) error {
						extensionHost = host
						return nil
					}}
				options := plugintest.Options{
					CriticalPluginIDs:             []string{"provider"},
					StopOnRuntimeFailurePluginIDs: []string{"optional"},
				}
				if err := plugintest.Start(t, options, leaf, optional, consumer, provider, pluginObserver(&client)); err != nil {
					t.Fatal(err)
				}
				assertReadiness(t, client, true)
				assertExtensionProviders(t, extensionHost, 1)
				close(trigger)
				synctest.Wait()

				list := supervisionList(t, client)
				assertPluginState(t, list, "provider", failed)
				assertPluginState(t, list, "consumer", waiting)
				assertPluginState(t, list, "leaf", waiting)
				assertReadiness(t, client, false)
				assertExtensionProviders(t, extensionHost, 0)
				if !slices.Equal(cleaned, []string{"leaf", "consumer", "provider"}) {
					t.Fatalf("应按依赖逆序清理，实际为 %v", cleaned)
				}

				time.Sleep(time.Second)
				synctest.Wait()
				list = supervisionList(t, client)
				assertReadiness(t, client, true)
				assertExtensionProviders(t, extensionHost, 1)
				history := assertPluginState(t, list, "provider", running).GetStateChanges()
				assertHistory(t, history, waiting, loading, running, failed, loading, running)
				assertRestart(t, history[3], history[4], failure, time.Second)
				providerRunning := history[5].GetSequence()
				for _, id := range []string{"consumer", "leaf"} {
					history := assertPluginState(t, list, id, running).GetStateChanges()
					assertHistory(t, history, waiting, loading, running, unloading, waiting, loading, running)
					if history[5].GetSequence() <= providerRunning {
						t.Fatalf("插件 %s 应在提供方恢复后重新启动：%v", id, history)
					}
				}
				history = assertPluginState(t, list, "optional", running).GetStateChanges()
				assertHistory(t, history, waiting, loading, running)
			})
		})
	}
}

func TestFailureBudgetCountsStartupTimeoutAndManagedFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var client kernelv1.PluginServiceClient
		failTask := make(chan struct{})
		attempts := 0
		plugin := testPlugin{id: "flaky", start: func(ctx context.Context, host sdk.Host) error {
			attempts++
			switch attempts {
			case 2:
				host.Go(func(ctx context.Context) error {
					select {
					case <-failTask:
						return errors.New("测试运行失败")
					case <-ctx.Done():
						return nil
					}
				})
				return nil
			case 3:
				<-ctx.Done()
				return ctx.Err()
			default:
				return errors.New("测试启动失败")
			}
		}}
		if err := plugintest.Start(t, plugintest.Options{}, plugin, pluginObserver(&client)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		for i, delay := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
			time.Sleep(delay - time.Nanosecond)
			synctest.Wait()
			assertPluginState(t, supervisionList(t, client), "flaky", failed)
			time.Sleep(time.Nanosecond)
			synctest.Wait()
			switch i {
			case 0:
				assertPluginState(t, supervisionList(t, client), "flaky", running)
				close(failTask)
				synctest.Wait()
			case 1:
				assertPluginState(t, supervisionList(t, client), "flaky", loading)
				time.Sleep(30 * time.Second)
				synctest.Wait()
			}
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		list := supervisionList(t, client)
		assertPluginState(t, list, "observer", running)
		history := assertPluginState(t, list, "flaky", failed).GetStateChanges()
		assertHistory(t, history, waiting, loading, failed, loading, running, failed, loading, failed, loading, failed, loading, failed)
		assertRestart(t, history[2], history[3], "测试启动失败", time.Second)
		assertRestart(t, history[5], history[6], "测试运行失败", 2*time.Second)
		assertRestart(t, history[7], history[8], "启动超时", 4*time.Second)
		assertRestart(t, history[9], history[10], "测试启动失败", 8*time.Second)
		if last := history[11].GetReason(); !strings.Contains(last, "测试启动失败") || !strings.Contains(last, "停止自动重启") {
			t.Fatalf("第 5 次失败应记录原因和停止重启：%s", last)
		}
	})
}

func TestRuntimeFailurePolicyStopsKernelBeforeRetry(t *testing.T) {
	for _, failedID := range []string{"desktop", "provider"} {
		t.Run(failedID, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				trigger := make(chan struct{})
				cause := errors.New("测试运行故障原始原因")
				var cleaned []string
				start := func(plugin testPlugin) testPlugin {
					register := plugin.start
					plugin.start = func(ctx context.Context, host sdk.Host) error {
						if register != nil {
							if err := register(ctx, host); err != nil {
								return err
							}
						}
						host.Defer(func() error { cleaned = append(cleaned, plugin.id); return nil })
						if plugin.id == failedID {
							host.Go(func(ctx context.Context) error {
								select {
								case <-trigger:
									return cause
								case <-ctx.Done():
									return nil
								}
							})
						}
						return nil
					}
					return plugin
				}
				provider := start(probeProvider())
				middle := start(testPlugin{id: "middle", dependencies: []string{probeService}, provides: []string{targetService},
					start: func(_ context.Context, host sdk.Host) error {
						testv1.RegisterTargetServiceServer(host, target{})
						return nil
					},
				})
				desktop := start(testPlugin{id: "desktop", dependencies: []string{targetService}})
				other := start(testPlugin{id: "other"})
				stop, err := plugintest.Launch(t, plugintest.Options{StopOnRuntimeFailurePluginIDs: []string{"desktop"}},
					other, desktop, middle, provider)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = stop() }()

				beforeFailure := time.Now()
				close(trigger)
				synctest.Wait()
				if !slices.Equal(cleaned, []string{"desktop", "middle", "provider", "other"}) {
					t.Errorf("故障应立即按依赖逆序清理整个组合，实际为 %v", cleaned)
				}
				if err := stop(); !errors.Is(err, cause) || !strings.Contains(err.Error(), failedID) ||
					!strings.Contains(err.Error(), "desktop") {
					t.Errorf("应保留故障插件、受影响插件和原始错误，实际为 %v", err)
				}
				if elapsed := time.Since(beforeFailure); elapsed != 0 {
					t.Errorf("整体关停前不应等待退避，实际耗时 %v", elapsed)
				}
			})
		})
	}
}

func TestCriticalStartupTimeoutStopsKernel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cleaned := false
		slow := testPlugin{id: "slow", start: func(ctx context.Context, host sdk.Host) error {
			host.Defer(func() error { cleaned = true; return nil })
			<-ctx.Done()
			return ctx.Err()
		}}
		started := time.Now()
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		err := kernel.Run(t.Context(), logger, []sdk.Plugin{slow}, kernel.Options{CriticalPluginIDs: []string{"slow"}})
		var critical *kernel.CriticalPluginStartError
		if !errors.As(err, &critical) || critical.PluginID != "slow" || !strings.Contains(critical.Err.Error(), "启动超时") {
			t.Fatalf("关键插件启动超时应返回插件和原因，实际为 %v", err)
		}
		if !cleaned || time.Since(started) != 30*time.Second {
			t.Fatalf("应在 30 秒超时后清理并退出，耗时 %s，已清理 %v", time.Since(started), cleaned)
		}
	})
}

func TestRestartDelayCapsAndResets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var client kernelv1.PluginServiceClient
		trigger := make(chan struct{})
		plugin := testPlugin{id: "flaky", start: func(_ context.Context, host sdk.Host) error {
			host.Go(func(ctx context.Context) error {
				select {
				case <-trigger:
					return errors.New("测试间歇故障")
				case <-ctx.Done():
					return nil
				}
			})
			return nil
		}}
		if err := plugintest.Start(t, plugintest.Options{}, plugin, pluginObserver(&client)); err != nil {
			t.Fatal(err)
		}
		// 每 4 分钟失败一次，避免触发 10 分钟内 5 次的停止条件。
		for _, step := range []struct {
			before time.Duration
			delay  time.Duration
		}{
			{0, 1}, {4, 2}, {4, 4}, {4, 8}, {4, 16}, {4, 32}, {4, 60}, {4, 60}, {10, 1},
		} {
			time.Sleep(step.before * time.Minute)
			delay := step.delay * time.Second
			trigger <- struct{}{}
			synctest.Wait()
			time.Sleep(delay)
			synctest.Wait()
			history := assertPluginState(t, supervisionList(t, client), "flaky", running).GetStateChanges()
			assertRestart(t, history[len(history)-3], history[len(history)-2], "测试间歇故障", delay)
		}
	})
}

func supervisionList(t *testing.T, client kernelv1.PluginServiceClient) *kernelv1.ListPluginsResponse {
	t.Helper()
	list, err := client.ListPlugins(t.Context(), &kernelv1.ListPluginsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func assertRestart(t *testing.T, failure, restart *kernelv1.PluginStateChange, cause string, delay time.Duration) {
	t.Helper()
	if !strings.Contains(failure.GetReason(), cause) {
		t.Errorf("失败记录应包含 %q，实际为 %v", cause, failure)
	}
	if elapsed := restart.GetChangedAt().AsTime().Sub(failure.GetChangedAt().AsTime()); elapsed != delay {
		t.Errorf("应退避 %s，实际为 %s", delay, elapsed)
	}
	if reason := restart.GetReason(); !strings.Contains(reason, fmt.Sprintf("退避 %s", delay)) || !strings.Contains(reason, "自动重启") {
		t.Errorf("重启记录缺少原因：%v", restart)
	}
}

func assertReadiness(t *testing.T, client kernelv1.PluginServiceClient, want bool) {
	t.Helper()
	resp, err := client.GetReadiness(t.Context(), &kernelv1.GetReadinessRequest{})
	if err != nil || resp.GetReady() != want {
		t.Fatalf("内核就绪状态应为 %v，实际为 %v，错误 %v", want, resp.GetReady(), err)
	}
}

func assertExtensionProviders(t *testing.T, host sdk.Host, want int) {
	t.Helper()
	providers, err := host.Providers(extensionService)
	if err != nil || len(providers) != want {
		t.Fatalf("应有 %d 个扩展点提供方，实际为 %v，错误 %v", want, providers, err)
	}
}
