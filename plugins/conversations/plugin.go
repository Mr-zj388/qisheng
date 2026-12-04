package conversations

import (
	"context"
	"embed"
	"fmt"
	"path/filepath"

	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

//go:embed migrations
var migrations embed.FS

//go:embed all:site
var site embed.FS

type plugin struct{ version string }

// New 创建日常会话和页面插件。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	const id = "conversations"
	return &kernelv1.Manifest{
		Id: id, Version: p.version, DisplayName: "会话", Description: "记录会话并在后台推进运行",
		Http: &kernelv1.HTTPManifest{Enabled: true},
		Web: &kernelv1.WebManifest{
			Entry: frontend.Entry(id, site),
			Pages: []*kernelv1.WebPage{
				{Route: "/conversations", ExportName: "ConversationPage"},
				{Route: "/conversations/:conversationId", ExportName: "ConversationPage"},
			},
			Navigation: []*kernelv1.WebNavigationItem{{Route: "/conversations", Label: "会话"}},
		},
		Provides: []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName},
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	storage, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得会话存储服务: %w", err)
	}
	paths, err := storagev1.NewStorageServiceClient(storage).GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return fmt.Errorf("获取会话存储目录: %w", err)
	}
	agents, err := host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得智能体服务: %w", err)
	}
	models, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得会话模型服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开会话索引: %w", err)
	}
	s := &service{
		ctx: ctx, root: filepath.Join(paths.GetFilesDir(), "sessions"), db: db, logger: host.Logger(),
		agents: agentsv1.NewAgentServiceClient(agents), models: modelsv1.NewModelServiceClient(models),
		sessions: make(map[string]*session),
	}
	if err := s.loadSessions(ctx); err != nil {
		return err
	}
	host.Defer(func() error { s.runs.Wait(); return nil })
	httpx.RegisterRouteProvider(host, &handler{service: s})
	return nil
}
