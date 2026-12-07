package projects

import (
	"context"
	"embed"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

//go:embed migrations
var migrations embed.FS

type plugin struct{ version string }

// New 创建项目登记插件。
func New(version string) sdk.Plugin { return &plugin{version: version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "projects", Version: p.version, DisplayName: "项目", Description: "登记本地项目目录并维护侧栏顺序",
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: projectsv1.ProjectService_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开项目数据库: %w", err)
	}
	projectsv1.RegisterProjectServiceServer(host, &handler{db: db})
	return nil
}
