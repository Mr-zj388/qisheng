package storage_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc/metadata"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"storage": func(json.RawMessage) (sdk.Plugin, error) { return storage.New("test"), nil },
	})
}

type consumer struct {
	id    string
	start func(context.Context, sdk.Host) error
}

func (p consumer) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: p.id,
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
		},
	}
}

func (p consumer) Start(ctx context.Context, host sdk.Host) error { return p.start(ctx, host) }

type startupConfigHost struct {
	sdk.Host
	config string
}

func (h startupConfigHost) Config(dst any) error { return json.Unmarshal([]byte(h.config), dst) }

func TestStorageRequiresDataDir(t *testing.T) {
	for _, tc := range []struct {
		name, config string
	}{
		{"缺失", "{}"},
		{"空串", `{"dataDir": ""}`},
		{"全为空白", `{"dataDir": " \t\n　 "}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var config yaml.Node
			if err := yaml.Load([]byte(tc.config), &config); err != nil {
				t.Fatal(err)
			}
			options := plugintest.Options{
				CriticalPluginIDs: []string{"storage"},
				ProfileConfig:     map[string]yaml.Node{"storage": config},
			}
			if err := plugintest.Start(t, options, plugintest.WithHelper("storage", nil)); err == nil || !strings.Contains(err.Error(), "dataDir") {
				t.Fatalf("无效的存储配置应导致启动失败并指出 dataDir：%v", err)
			}
			host := startupConfigHost{config: tc.config}
			if err := storage.New("test").Start(t.Context(), host); err == nil || !strings.Contains(err.Error(), "storage.dataDir") {
				t.Fatalf("插件入口也应拒绝无效配置并指出 storage.dataDir：%v", err)
			}
		})
	}
}

func TestStoragePathsFollowCaller(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	ids := []string{"notes", "todos"}
	paths := make([]*storagev1.GetPathsResponse, len(ids))
	plugins := []sdk.Plugin{plugintest.WithHelper("storage", nil)}
	for i, id := range ids {
		plugins = append(plugins, consumer{id: id, start: func(ctx context.Context, host sdk.Host) error {
			conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
			if err != nil {
				return err
			}
			// 请求元数据尝试冒用另一个实际在运行的调用方身份。
			other := ids[1-i]
			ctx = metadata.AppendToOutgoingContext(ctx, "caller-id", other, "caller_id", other, "x-plugin-id", other)
			paths[i], err = storagev1.NewStorageServiceClient(conn).GetPaths(ctx, &storagev1.GetPathsRequest{})
			return err
		}})
	}
	var config yaml.Node
	if err := config.Encode(map[string]string{"dataDir": dataDir}); err != nil {
		t.Fatal(err)
	}
	options := plugintest.Options{
		CriticalPluginIDs: append([]string{"storage"}, ids...),
		ProfileConfig:     map[string]yaml.Node{"storage": config},
	}
	stop, err := plugintest.Launch(t, options, plugins...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	for i, id := range ids {
		dir := filepath.Join(dataDir, "plugins", id)
		if got, want := paths[i].GetDatabasePath(), filepath.Join(dir, id+".db"); got != want {
			t.Errorf("插件 %s 的数据库路径为 %q，期望 %q", id, got, want)
		}
		if got, want := paths[i].GetFilesDir(), filepath.Join(dir, "files"); got != want {
			t.Errorf("插件 %s 的文件目录为 %q，期望 %q", id, got, want)
		}
		if info, err := os.Stat(paths[i].GetFilesDir()); err != nil || !info.IsDir() {
			t.Errorf("插件 %s 的文件目录未创建，得到 %v，错误 %v", id, info, err)
		}
	}

	// 使用插件分配的文件目录写入资料，下次启动仍能通过同一调用方读回。
	const content = "重新启动后保留的资料"
	path := filepath.Join(paths[0].GetFilesDir(), "note.txt")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	firstPaths := paths[0]
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if err := plugintest.Start(t, options, plugins...); err != nil {
		t.Fatal(err)
	}
	if paths[0].GetFilesDir() != firstPaths.GetFilesDir() || paths[0].GetDatabasePath() != firstPaths.GetDatabasePath() {
		t.Fatalf("重新启动后存储路径改变：%v，原路径 %v", paths[0], firstPaths)
	}
	if got, err := os.ReadFile(filepath.Join(paths[0].GetFilesDir(), "note.txt")); err != nil || string(got) != content {
		t.Fatalf("重新启动后读取资料：%q，%v", got, err)
	}
}
