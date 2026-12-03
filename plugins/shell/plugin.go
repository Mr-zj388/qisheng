package shell

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

// site 中保留未构建提示，前端构建只覆盖 site/dist。
//
//go:embed site
var site embed.FS

type plugin struct {
	version string
}

// New 创建提供前端外壳的插件。
func New(version string) sdk.Plugin {
	return &plugin{version: version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "shell",
		Version:     p.version,
		DisplayName: "前端外壳",
		Description: "提供奇胜工作台和设置页面",
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(_ context.Context, host sdk.Host) error {
	index, err := fs.ReadFile(site, "site/dist/index.html")
	if errors.Is(err, fs.ErrNotExist) {
		index, err = fs.ReadFile(site, "site/unbuilt.html")
	}
	if err != nil {
		return fmt.Errorf("读取前端外壳入口: %w", err)
	}
	page, err := template.New("index").Parse(string(index))
	if err != nil {
		return fmt.Errorf("解析前端外壳入口: %w", err)
	}
	httpx.RegisterRouteProvider(host, siteHandler{page: page, logger: host.Logger()})
	return nil
}
