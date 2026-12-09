package kernel_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"google.golang.org/protobuf/types/known/structpb"
)

type testPlugin struct {
	id                   string
	provides             []string
	hookProvides         []*kernelv1.ServiceProvision
	dependencies         []string
	optionalDependencies []string
	publishes            []string
	subscribes           []string
	startupTimeoutMS     int32
	setRequester         bool
	secretNamePrefixes   []string
	configSchema         *structpb.Struct
	http                 *kernelv1.HTTPManifest
	web                  *kernelv1.WebManifest
	start                func(context.Context, sdk.Host) error
}

func (p testPlugin) Manifest() *kernelv1.Manifest {
	manifest := &kernelv1.Manifest{
		Id: p.id, DisplayName: p.id, StartupTimeoutMs: p.startupTimeoutMS,
		Publishes: p.publishes, Subscribes: p.subscribes,
		ConfigSchema: p.configSchema, Http: p.http, Web: p.web,
	}
	if p.setRequester || len(p.secretNamePrefixes) > 0 {
		manifest.Permissions = &kernelv1.Permissions{
			SetRequester: p.setRequester, SecretNamePrefixes: p.secretNamePrefixes,
		}
	}
	for _, name := range p.provides {
		manifest.Provides = append(manifest.Provides, &kernelv1.ServiceProvision{ServiceName: name})
	}
	manifest.Provides = append(manifest.Provides, p.hookProvides...)
	for _, name := range p.dependencies {
		manifest.Dependencies = append(manifest.Dependencies, &kernelv1.ServiceDependency{ServiceName: name})
	}
	for _, name := range p.optionalDependencies {
		manifest.Dependencies = append(manifest.Dependencies, &kernelv1.ServiceDependency{ServiceName: name, Optional: true})
	}
	return manifest
}

func (p testPlugin) Start(ctx context.Context, host sdk.Host) error {
	return p.start(ctx, host)
}

func TestRunStopsPluginsAndCleanupsInReverseOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		var events []string
		var firstCtx context.Context
		var logs bytes.Buffer
		releaseWorker := make(chan struct{})
		workerStopped := make(chan struct{})
		plugins := []sdk.Plugin{
			testPlugin{id: "first", provides: []string{probeService}, start: func(ctx context.Context, host sdk.Host) error {
				testv1.RegisterProbeServiceServer(host, probe{})
				firstCtx = ctx
				events = append(events, "start first")
				host.Defer(func() error {
					if ctx.Err() == nil {
						t.Error("清理 first 前应取消其实例上下文")
					}
					events = append(events, "stop first")
					return nil
				})
				return nil
			}},
			testPlugin{id: "second", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
				events = append(events, "start second")
				host.Logger().Info("测试插件日志")
				host.Defer(func() error {
					if firstCtx.Err() != nil {
						t.Error("停止 second 时 first 应仍在运行")
					}
					select {
					case <-workerStopped:
					default:
						t.Error("清理较早登记的动作前应等待后台任务退出")
					}
					events = append(events, "cleanup second")
					return nil
				})
				host.Go(func(ctx context.Context) error {
					<-ctx.Done()
					<-releaseWorker
					close(workerStopped)
					return nil
				})
				host.Defer(func() error {
					events = append(events, "release second")
					close(releaseWorker)
					return nil
				})
				cancel()
				return nil
			}},
		}
		logger := slog.New(slog.NewTextHandler(&logs, nil))
		if err := kernel.Run(ctx, logger, plugins, kernel.Options{}); err != nil {
			t.Fatal(err)
		}
		want := []string{"start first", "start second", "release second", "cleanup second", "stop first"}
		if !slices.Equal(events, want) {
			t.Errorf("插件观察到的顺序为 %v，期望 %v", events, want)
		}
		if !strings.Contains(logs.String(), "msg=测试插件日志 plugin_id=second") {
			t.Errorf("插件日志缺少插件 ID：%s", &logs)
		}
	})
}

func TestRunRollsBackAfterCriticalStartError(t *testing.T) {
	startErr := errors.New("启动失败")
	cleanupErr := errors.New("清理失败")
	var cleaned []string
	plugins := []sdk.Plugin{
		testPlugin{id: "first", provides: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeServiceServer(host, probe{})
			host.Defer(func() error {
				cleaned = append(cleaned, "first")
				return nil
			})
			return nil
		}},
		testPlugin{id: "second", provides: []string{targetService}, dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
			host.Defer(func() error {
				cleaned = append(cleaned, "second")
				return cleanupErr
			})
			return startErr
		}},
		testPlugin{id: "third", dependencies: []string{targetService}, start: func(context.Context, sdk.Host) error {
			t.Error("启动失败后仍启动了 third")
			return nil
		}},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := kernel.Run(t.Context(), logger, plugins, kernel.Options{CriticalPluginIDs: []string{"second"}})
	var critical *kernel.CriticalPluginStartError
	if !errors.As(err, &critical) || critical.PluginID != "second" || !errors.Is(err, startErr) || !errors.Is(err, cleanupErr) {
		t.Errorf("应返回启动和清理错误，实际为 %v", err)
	}
	if !slices.Equal(cleaned, []string{"second", "first"}) {
		t.Errorf("清理顺序为 %v，期望先 second 后 first", cleaned)
	}
}
