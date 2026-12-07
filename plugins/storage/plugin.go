package storage

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
)

type plugin struct {
	version string
	dataDir string
}

// New 创建从入口取得数据目录的存储插件。
func New(version, dataDir string) sdk.Plugin {
	return &plugin{version: version, dataDir: dataDir}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "storage",
		Version:     p.version,
		DisplayName: "存储",
		Description: "分配插件专属的数据库路径和文件目录",
		Provides:    []*kernelv1.ServiceProvision{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
	}
}

func (p *plugin) Start(_ context.Context, host sdk.Host) error {
	root, err := filepath.Abs(p.dataDir)
	if err != nil {
		return fmt.Errorf("解析存储的数据目录: %w", err)
	}
	storagev1.RegisterStorageServiceServer(host, &handler{pluginsDir: filepath.Join(root, "plugins")})
	return nil
}
