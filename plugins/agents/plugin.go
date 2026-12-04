package agents

import (
	"context"
	"embed"
	"fmt"

	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	storagev1 "github.com/Mr-zj388/qisheng/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

//go:embed migrations
var migrations embed.FS

type plugin struct{ version string }

// New 创建默认智能体和单次运行推进的插件。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "agents", Version: p.version, DisplayName: "智能体", Description: "管理默认智能体并推进运行",
		Provides: []*kernelv1.ServiceProvision{{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得智能体的模型服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开智能体数据库: %w", err)
	}
	agentsv1.RegisterAgentServiceServer(host, &handler{db: db, models: modelsv1.NewModelServiceClient(conn)})
	return nil
}
