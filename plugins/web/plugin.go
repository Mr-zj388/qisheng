// Package web 通过工具服务提供网页搜索与网页抓取。
package web

import (
	"context"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/egress"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	webv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/web/v1"
	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	searchName = "web_search"
	fetchName  = "web_fetch"
)

type plugin struct{ version string }

type config struct {
	SearchProvider string `json:"searchProvider,omitempty" jsonschema:"网页搜索提供方插件 ID，默认为 exa"`
}

// New 创建网页工具插件。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	schema, err := jsonschema.For[config](nil)
	if err != nil {
		panic(err)
	}
	settings, err := sdk.ConfigSchema(schema)
	if err != nil {
		panic(err)
	}
	declaration, _ := structpb.NewStruct(map[string]any{"toolNames": []any{searchName, fetchName}})
	return &kernelv1.Manifest{
		Id: "web", Version: p.version, DisplayName: "网页", Description: "搜索互联网并抓取网页正文",
		ConfigSchema: settings,
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: toolsv1.ToolProvider_ServiceDesc.ServiceName, Declaration: declaration}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: egressv1.EgressService_ServiceDesc.ServiceName},
			{ServiceName: webv1.WebSearchProvider_ServiceDesc.ServiceName},
		},
	}
}

func (*plugin) Start(_ context.Context, host sdk.Host) error {
	var cfg config
	if err := host.Config(&cfg); err != nil {
		return fmt.Errorf("读取网页配置: %w", err)
	}
	if cfg.SearchProvider == "" {
		cfg.SearchProvider = "exa"
	}
	client, err := egress.NewClient(host)
	if err != nil {
		return fmt.Errorf("创建网页客户端: %w", err)
	}
	toolsv1.RegisterToolProviderServer(host, &handler{client: client, host: host, provider: cfg.SearchProvider})
	return nil
}
