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
			if err := plugintest.Start(t, options, storage.New("test")); err == nil || !strings.Contains(err.Error(), "dataDir") {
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
	dataDir := t.TempDir()
	ids := []string{"notes", "todos"}
	paths := make([]*storagev1.GetPathsResponse, len(ids))
	plugins := []sdk.Plugin{storage.New("test")}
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
	if err := plugintest.Start(t, plugintest.Options{ProfileConfig: map[string]yaml.Node{"storage": config}}, plugins...); err != nil {
		t.Fatal(err)
	}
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
}
