// Package tools 提供工具目录、审批与调用能力。
package tools

import (
	"context"
	"embed"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

//go:embed all:site
var site embed.FS

//go:embed migrations
var migrations embed.FS

type plugin struct{ version string }

// New 创建工具与审批插件。
func New(version string) sdk.Plugin { return &plugin{version: version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	declaration, _ := structpb.NewStruct(map[string]any{"toolNames": []any{"current_time"}})
	return &kernelv1.Manifest{
		Id: "tools", Version: p.version, DisplayName: "工具与审批", Description: "管理工具、审批模式与放行规则",
		Http: &kernelv1.HTTPManifest{Enabled: true, ControlTokenPathPrefixes: []string{apiPath + "/"}},
		Web: &kernelv1.WebManifest{
			Entry:    frontend.Entry("tools", site),
			Settings: []*kernelv1.WebSettingsSection{{Id: "tools", Label: "工具与审批", ExportName: "ToolSettings"}},
		},
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ToolService_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ApprovalRuleService_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ToolProvider_ServiceDesc.ServiceName, Declaration: declaration},
		},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ToolProvider_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得工具清单服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开工具数据库: %w", err)
	}
	storageConn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得工具存储服务: %w", err)
	}
	rpc := storagev1.NewStorageServiceClient(storageConn)
	paths, err := rpc.GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return fmt.Errorf("取得工具文件目录: %w", err)
	}
	files, err := filestore.Open(paths.GetFilesDir())
	if err != nil {
		return fmt.Errorf("打开工具文件目录: %w", err)
	}
	host.Defer(files.Close)
	handles := storage.NewClient(rpc, host.Logger(), storage.WithDelegateCode(func(err error) uint32 {
		return uint32(status.Code(err))
	}))
	h := &handler{
		storage: handles, files: files,
		db: db, host: host, plugins: kernelv1.NewPluginServiceClient(conn),
	}
	httpx.RegisterRouteProvider(host, h)
	toolsv1.RegisterToolServiceServer(host, h)
	toolsv1.RegisterApprovalRuleServiceServer(host, h)
	toolsv1.RegisterToolProviderServer(host, &timeProvider{})
	return nil
}
