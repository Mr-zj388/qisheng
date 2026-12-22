package agents

import (
	"context"
	"embed"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
)

//go:embed migrations
var migrations embed.FS

//go:embed all:site
var site embed.FS

type plugin struct{ version string }

// New 创建默认智能体和单次运行推进的插件。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	const id = "agents"
	return &kernelv1.Manifest{
		Id: id, Version: p.version, DisplayName: "智能体", Description: "管理默认智能体并推进运行",
		Http: &kernelv1.HTTPManifest{Enabled: true, ControlTokenPathPrefixes: []string{"/api/agents/control/"}},
		Web: &kernelv1.WebManifest{
			Entry:    frontend.Entry(id, site),
			Settings: []*kernelv1.WebSettingsSection{{Id: "agent", Label: "智能体", ExportName: "AgentSettings"}},
		},
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: toolsv1.ToolService_ServiceDesc.ServiceName},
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
	tools, err := host.Dependency(toolsv1.ToolService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	blobs, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	h := &handler{db: db, tools: toolsv1.NewToolServiceClient(tools), storage: storage.NewClient(storagev1.NewStorageServiceClient(blobs), host.Logger()), models: modelsv1.NewModelServiceClient(conn), logger: host.Logger()}
	agentsv1.RegisterAgentServiceServer(host, h)
	httpx.RegisterRouteProvider(host, h)
	return nil
}
