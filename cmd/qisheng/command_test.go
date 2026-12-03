package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/plugins/server"
	"github.com/Mr-zj388/qisheng/sdk"
)

const stopKernelTestDataDir = "QISHENG_TEST_STOP_KERNEL_DATA_DIR"

// 测试子进程走真实 serve 命令和 server 插件，由测试插件发起内核 RPC。
func TestServeExitsAfterStopKernel(t *testing.T) {
	if dataDir := os.Getenv(stopKernelTestDataDir); dataDir != "" {
		cmd := newRootCommand(stopKernelPlugin{Plugin: server.New(version)})
		cmd.SetArgs([]string{"serve", "--profile", "headless", "--data-dir", dataDir})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestServeExitsAfterStopKernel$")
	cmd.Env = append(cmd.Environ(), stopKernelTestDataDir+"="+filepath.Join(t.TempDir(), "data"))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("StopKernel 后 serve 子进程应以 0 退出，实际为 %v：%s", err, output)
	}
	ack := strings.Index(string(output), "已确认 StopKernel")
	stopped := strings.Index(string(output), "msg=插件已停止 plugin_id=server")
	if ack < 0 || stopped <= ack {
		t.Fatalf("应收到 StopKernel 的确认并停止 server：%s", output)
	}
}

type stopKernelPlugin struct {
	sdk.Plugin
}

func (p stopKernelPlugin) Manifest() *kernelv1.Manifest {
	manifest := p.Plugin.Manifest()
	manifest.Dependencies = append(manifest.Dependencies,
		&kernelv1.ServiceDependency{ServiceName: kernelv1.KernelService_ServiceDesc.ServiceName},
		&kernelv1.ServiceDependency{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
	)
	return manifest
}

func (p stopKernelPlugin) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(kernelv1.KernelService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	pluginConn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	if err := p.Plugin.Start(ctx, host); err != nil {
		return err
	}
	client := kernelv1.NewKernelServiceClient(conn)
	host.Go(func(ctx context.Context) error {
		plugins := kernelv1.NewPluginServiceClient(pluginConn)
		watchCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		states, err := plugins.WatchPluginStates(watchCtx, &kernelv1.WatchPluginStatesRequest{})
		if err != nil {
			return err
		}
		for {
			event, err := states.Recv()
			if err != nil {
				return err
			}
			if change := event.GetChange(); change.GetPluginId() == "server" && change.GetState() == kernelv1.PluginState_PLUGIN_STATE_RUNNING {
				break
			}
		}
		cancel()
		if _, err := client.StopKernel(ctx, &kernelv1.StopKernelRequest{}); err != nil {
			return err
		}
		host.Logger().Info("已确认 StopKernel")
		return nil
	})
	return nil
}
