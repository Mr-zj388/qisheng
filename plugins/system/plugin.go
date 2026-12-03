package system

import (
	"context"
	"embed"
	"io/fs"
	"strings"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk"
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
	const page = "/system/plugins"
	web := &kernelv1.WebManifest{
		Navigation: []*kernelv1.WebNavigationItem{{Label: "插件", Route: page}},
		Pages:      []*kernelv1.WebPage{{Route: page, ExportName: "PluginListPage"}},
	}
	entries, _ := fs.Glob(site, "site/dist/assets/index-*.js")
	if len(entries) == 1 {
		web.Entry = assetPrefix + strings.TrimPrefix(entries[0], "site/dist/")
	}
	web.Entry = frontendEntry(web.Entry)
	return &kernelv1.Manifest{
		Id:          "system",
		Version:     p.version,
		DisplayName: "系统",
		Description: "查看插件的状态、依赖和状态变化记录",
		Http:        &kernelv1.HTTPManifest{Enabled: true},
		Web:         web,
		Provides:    []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	httpx.RegisterRouteProvider(host, handler{plugins: kernelv1.NewPluginServiceClient(conn), logger: host.Logger()})
	return nil
}
