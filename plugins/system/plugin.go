package system

import (
	"context"
	"embed"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

// 保留占位文件，使未构建前端时也能编译 Go 程序。
//
//go:embed all:site
var site embed.FS

const assetPrefix = "/plugins/system/"

type plugin struct{ version string }

// New 创建提供插件诊断接口和页面的系统插件。
func New(version string) sdk.Plugin {
	return &plugin{version: version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	const id = "system"
	const page = "/system/plugins"
	web := &kernelv1.WebManifest{
		Entry:      frontend.Entry(id, site),
		Navigation: []*kernelv1.WebNavigationItem{{Label: "插件", Route: page}},
		Pages:      []*kernelv1.WebPage{{Route: page, ExportName: "PluginListPage"}},
	}
	return &kernelv1.Manifest{
		Id:          id,
		Version:     p.version,
		DisplayName: "系统",
		Description: "查看插件的状态、依赖和状态变化记录",
		Http:        &kernelv1.HTTPManifest{Enabled: true, ControlTokenPathPrefixes: []string{pluginsPath + "/"}},
		Web:         web,
		Provides:    []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
			{ServiceName: kernelv1.PluginControlService_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("获取内核插件状态服务: %w", err)
	}
	controlConn, err := host.Dependency(kernelv1.PluginControlService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("获取内核插件控制服务: %w", err)
	}
	httpx.RegisterRouteProvider(host, handler{
		plugins: kernelv1.NewPluginServiceClient(conn),
		control: kernelv1.NewPluginControlServiceClient(controlConn),
		logger:  host.Logger(),
	})
	return nil
}
