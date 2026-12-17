package plugintest

import (
	"context"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/storageserver"
)

// NewStorage 在测试提供的临时数据目录中分配插件专属路径并提供只读文件句柄。
// 数据库由调用方通过 sdk/sqlite.Open 创建。重启测试可以复用同一个目录。
func NewStorage(dataDir string) sdk.Plugin { return storagePlugin{dataDir: dataDir} }

type storagePlugin struct{ dataDir string }

func (storagePlugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "storage", Version: "0.0.0", DisplayName: "测试存储",
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName}},
	}
}

func (p storagePlugin) Start(_ context.Context, host sdk.Host) error {
	return storageserver.Register(host, p.dataDir)
}
