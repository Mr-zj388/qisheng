package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"go.yaml.in/yaml/v4"
)

const stopKernelTestDataDir = "QISHENG_TEST_STOP_KERNEL_DATA_DIR"

func TestServeRejectsInvalidProfile(t *testing.T) {
	for _, tc := range []struct {
		name, config, field, reason string
	}{
		{"HTTP 服务仅支持进程内", "plugins: [{id: server, mode: out_of_process}]", "plugins.server.mode", "仅支持进程内"},
		{"桌面插件仅支持进程内", "plugins: [{id: desktop, mode: out_of_process}]", "plugins.desktop.mode", "仅支持进程内"},
		{"启停不能为 null", "plugins: [{id: system, enabled: null}]", "plugins.system.enabled", "必须是布尔值"},
		{"运行方式不能为 null", "plugins: [{id: secrets, mode: null}]", "plugins.secrets.mode", "out_of_process"},
		{"重复键不能掩盖停用受保护插件", "plugins: [{id: system, enabled: false, config: {example: 1, example: 2}}]", "第 1 行", `重复键 "example"`},
		{"组合顶层别名重复键", "&k plugins: [{id: system, enabled: false}]\n*k : [{id: system, enabled: true}]", "第 2 行", `重复键 "plugins"`},
		{"别名重复键不能覆盖受保护插件启停", "plugins: [{id: system, &k enabled: false, *k : true}]", "第 1 行", `重复键 "enabled"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			load := func(name string) ([]profiles.Plugin, error) {
				return profiles.Parse("profiles/"+name+".yaml", []byte(tc.config))
			}
			cmd := newRootCommand(load, func(string, *datadir.Instance) []sdk.Plugin {
				t.Fatal("组合无效时不应装配插件")
				return nil
			})
			cmd.SetArgs([]string{"serve", "--profile", "headless"})
			err := cmd.ExecuteContext(t.Context())
			if err == nil || !strings.Contains(err.Error(), "组合文件 profiles/headless.yaml") ||
				!strings.Contains(err.Error(), tc.field) || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("应在启动前指出组合文件、插件和错误原因：%v", err)
			}
		})
	}
}

func TestServeReportsUserConfigPath(t *testing.T) {
	for _, tc := range []struct{ field, config string }{
		{"plugins.desktop.mode", "plugins: {desktop: {mode: out_of_process}}"},
		{"plugins.storage.dataDir", "plugins: {storage: {dataDir: /other}}"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			dataDir := testpath.TempDir(t)
			path := filepath.Join(dataDir, "config.yaml")
			if err := os.WriteFile(path, []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := newRootCommand(profiles.Load, builtinPlugins)
			cmd.SetArgs([]string{"serve", "--profile", "headless", "--data-dir", dataDir})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err := cmd.ExecuteContext(ctx)
			if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("启动错误应包含可直接使用的配置文件路径和字段名: %v", err)
			}
		})
	}
}

func TestServeReportsStartupPaths(t *testing.T) {
	for _, tc := range []struct{ path, action string }{
		{"data", "创建数据目录"},
		{"data/run", "保护运行目录"},
		{"data/logs", "创建日志目录"},
		{"data/state/plugins.json", "解析插件启停状态"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			// 运行目录按实际路径校验，临时目录可能使用短文件名或不同的大小写。
			root, err := filepath.EvalSymlinks(testpath.TempDir(t))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, tc.path)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := newRootCommand(profiles.Load, builtinPlugins)
			cmd.SetArgs([]string{"serve", "--profile", "headless", "--data-dir", filepath.Join(root, "data")})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			err = cmd.ExecuteContext(ctx)
			if err == nil || !strings.Contains(err.Error(), tc.action+" "+path) {
				t.Fatalf("启动错误应直接显示路径 %s：%v", path, err)
			}
		})
	}
}

func TestServeAppliesUserPluginOverrides(t *testing.T) {
	const profile = `plugins:
  - {id: server, critical: true}
  - {id: storage, critical: true}
  - {id: auth, critical: true}
  - {id: projects, mode: out_of_process, enabled: false}
`
	for _, tc := range []struct {
		name, userConfig, want string
	}{
		{"采用组合值", "", "projects\t已停用\t进程外"},
		{"采用用户覆盖", "plugins: {projects: {mode: in_process, enabled: true}}", "projects\t运行中\t进程内"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := testpath.TempDir(t)
			if tc.userConfig != "" {
				if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte(tc.userConfig), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			load := func(name string) ([]profiles.Plugin, error) {
				return profiles.Parse("profiles/"+name+".yaml", []byte(profile))
			}
			cmd := newRootCommand(load, builtinPlugins)
			cmd.SetArgs([]string{"serve", "--profile", "headless", "--data-dir", dataDir})
			cmd.SetErr(io.Discard)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			finished := make(chan error, 1)
			go func() { finished <- cmd.ExecuteContext(ctx) }()
			t.Cleanup(func() {
				cancel()
				if err := <-finished; err != nil {
					t.Errorf("运行测试实例: %v", err)
				}
			})
			waitForConsoleProbe(t, func() bool {
				status := newStatusCommand()
				status.SetArgs([]string{"--data-dir", dataDir})
				var output strings.Builder
				status.SetOut(&output)
				return status.ExecuteContext(ctx) == nil && strings.Contains(output.String(), tc.want)
			})
		})
	}
}

func TestServeRejectsStorageDataDirInProfile(t *testing.T) {
	var config yaml.Node
	if err := config.Encode(map[string]string{"dataDir": t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	load := func(string) ([]profiles.Plugin, error) {
		return []profiles.Plugin{{ID: "storage", Config: config}}, nil
	}
	cmd := newRootCommand(load, builtinPlugins)
	cmd.SetArgs([]string{"serve", "--profile", "headless", "--data-dir", testpath.TempDir(t)})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := cmd.ExecuteContext(ctx)
	if err == nil || !strings.Contains(err.Error(), "组合文件 profiles/headless.yaml") ||
		!strings.Contains(err.Error(), "plugins.storage.config.dataDir") ||
		!strings.Contains(err.Error(), "由应用入口传入") {
		t.Fatalf("启动失败应指出组合文件和由应用入口注入的字段：%v", err)
	}
}

func TestBuiltinRequesterPermission(t *testing.T) {
	var authorized []string
	for _, plugin := range builtinPlugins(t.TempDir(), nil) {
		manifest := plugin.Manifest()
		if manifest.GetPermissions().GetSetRequester() {
			authorized = append(authorized, manifest.GetId())
		}
	}
	if !slices.Equal(authorized, []string{"server"}) {
		t.Fatalf("内置插件中只有 server 可声明设定请求者，实际声明者为 %v", authorized)
	}
}

func TestStatusNegotiatesRuntimeDetails(t *testing.T) {
	dataDir := testpath.TempDir(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	finished := make(chan error, 1)
	go func() {
		selection := []profiles.Plugin{
			{ID: "server", Critical: true}, {ID: "storage"}, {ID: "auth"},
			{ID: "processprobe"}, {ID: "disabledprobe", Enabled: new(false)},
		}
		finished <- serve(ctx, io.Discard, dataDir, "headless", selection, func(dir string, instance *datadir.Instance) []sdk.Plugin {
			return append(builtinPlugins(dir, instance), statusProcessProbe{"processprobe"}, statusProcessProbe{"disabledprobe"})
		}, false)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-finished; err != nil {
			t.Errorf("停止测试实例: %v", err)
		}
	})
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var lastOutput string
	var lastErr error
	for ctx.Err() == nil {
		cmd := newStatusCommand()
		var output strings.Builder
		cmd.SetOut(&output)
		cmd.SetArgs([]string{"--data-dir", dataDir})
		lastErr = cmd.ExecuteContext(ctx)
		lastOutput = output.String()
		if lastErr == nil && strings.Contains(lastOutput, "processprobe\t运行中\t进程外\tPID 4242") {
			if !strings.Contains(lastOutput, "disabledprobe\t已停用\t进程外\n") {
				t.Fatalf("扩展响应缺少停用状态或报告了无效的 PID：%s", lastOutput)
			}
			assertLegacyInstanceStatus(t, ctx, dataDir)
			return
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
	t.Fatalf("状态命令未显示进程外适配器的 PID：%s，%v", lastOutput, lastErr)
}

func assertLegacyInstanceStatus(t *testing.T, ctx context.Context, dataDir string) {
	t.Helper()
	client := newLocalHTTPClient(dataDir)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://qisheng/api/server/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Code    int
		Message string
		Data    struct {
			Profile  string
			Version  string
			HTTPPort int
			Plugins  []struct{ ID, State string }
		}
	}
	decoder := json.NewDecoder(resp.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("旧请求收到不兼容字段：%v", err)
	}
	if resp.StatusCode != http.StatusOK || body.Code != http.StatusOK || body.Data.Profile != "headless" {
		t.Fatalf("旧请求的状态响应无效：HTTP %d，%+v", resp.StatusCode, body)
	}
	states := make(map[string]string)
	for _, plugin := range body.Data.Plugins {
		states[plugin.ID] = plugin.State
	}
	if states["processprobe"] != "PLUGIN_STATE_RUNNING" || states["disabledprobe"] != "PLUGIN_STATE_UNLOADED" {
		t.Fatalf("旧请求应收到旧版识别的插件状态：%v", states)
	}
}

type statusProcessProbe struct{ id string }

func (p statusProcessProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: p.id}
}

func (statusProcessProbe) Start(context.Context, sdk.Host) error { return nil }

func (statusProcessProbe) PID() uint32 { return 4242 }

// 测试子进程走真实 serve 命令和 server 插件，由测试插件发起内核 RPC。
func TestServeExitsAfterStopKernel(t *testing.T) {
	if dataDir := os.Getenv(stopKernelTestDataDir); dataDir != "" {
		cmd := newRootCommand(profiles.Load, func(dataDir string, instance *datadir.Instance) []sdk.Plugin {
			plugins := builtinPlugins(dataDir, instance)
			for i, plugin := range plugins {
				if plugin.Manifest().GetId() == "server" {
					plugins[i] = stopKernelPlugin{Plugin: plugin}
				}
			}
			return append(plugins, startupProbe{manifest: &kernelv1.Manifest{Id: "inactive"}})
		})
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
	dataDir := testpath.TempDir(t)
	if err := os.WriteFile(filepath.Join(dataDir, "config.yaml"), []byte("plugins: {inactive: {}}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestServeExitsAfterStopKernel$")
	cmd.Env = append(cmd.Environ(), stopKernelTestDataDir+"="+dataDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("StopKernel 后 serve 子进程应以 0 退出，实际为 %v：%s", err, output)
	}
	ack := strings.Index(string(output), "已确认 StopKernel")
	stopped := strings.Index(string(output), "msg=插件已停止 plugin_id=server")
	if ack < 0 || stopped <= ack {
		t.Fatalf("应收到 StopKernel 的确认并停止 server：%s", output)
	}
	if info, err := os.Stat(filepath.Join(dataDir, "plugins", "server", "files")); err != nil || !info.IsDir() {
		t.Fatalf("headless 的存储服务应使用 --data-dir 创建文件目录，得到 %v，错误 %v", info, err)
	}
	if !strings.Contains(string(output), "level=WARN msg=忽略当前组合未启用插件的用户配置 plugin_id=inactive") {
		t.Errorf("应对已登记但未选中的插件配置记录警告：%s", output)
	}
}

type stopKernelPlugin struct {
	sdk.Plugin
}

func (p stopKernelPlugin) Manifest() *kernelv1.Manifest {
	manifest := p.Plugin.Manifest()
	manifest.Dependencies = append(manifest.Dependencies,
		&kernelv1.ServiceDependency{ServiceName: kernelv1.KernelService_ServiceDesc.ServiceName},
		&kernelv1.ServiceDependency{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
	)
	return manifest
}

func (p stopKernelPlugin) Start(ctx context.Context, host sdk.Host) error {
	storageConn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	if _, err := storagev1.NewStorageServiceClient(storageConn).GetPaths(ctx, &storagev1.GetPathsRequest{}); err != nil {
		return err
	}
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
		list, err := plugins.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
		if err != nil {
			return err
		}
		// 只加载组合列出的插件，用户配置中的 inactive 不会因此被加载。
		selection, err := profiles.Load("headless")
		if err != nil {
			return err
		}
		var want, got []string
		for _, entry := range selection {
			want = append(want, entry.ID)
		}
		for _, entry := range list.GetPlugins() {
			got = append(got, entry.GetManifest().GetId())
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("组合应只加载 %v，实际为 %v", want, got)
		}
		if _, err := client.StopKernel(ctx, &kernelv1.StopKernelRequest{}); err != nil {
			return err
		}
		host.Logger().Info("已确认 StopKernel")
		return nil
	})
	return nil
}
