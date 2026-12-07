package shell

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/google/jsonschema-go/jsonschema"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// site 中保留未构建提示，前端构建只覆盖 site/dist。
//
//go:embed site
var site embed.FS

//go:embed migrations
var migrations embed.FS

type plugin struct {
	version string
}

type config struct {
	HomeRoute string `json:"homeRoute,omitempty" jsonschema:"首页跳转目标，填写已声明且不含参数的插件页面路径"`
}

var configSchema = func() *structpb.Struct {
	schema, err := jsonschema.For[config](nil)
	if err != nil {
		panic(err)
	}
	schema.Properties["homeRoute"].MinLength = new(1)
	result, err := sdk.ConfigSchema(schema)
	if err != nil {
		panic(err)
	}
	return result
}()

const entryPath = "/"

// New 创建提供前端外壳的插件。
func New(version string) sdk.Plugin {
	return &plugin{version: version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	// Vite 的哈希文件名随构建改变，按嵌入的实际资源声明精确路径。
	assets, _ := fs.Glob(site, "site/dist/assets/*")
	publicPaths := []string{entryPath, "/settings", "/plugins/shell/", "/plugins/shell/index.html"}
	for _, asset := range assets {
		publicPaths = append(publicPaths, assetPrefix+strings.TrimPrefix(asset, "site/dist/"))
	}
	return &kernelv1.Manifest{
		Id:           "shell",
		Version:      p.version,
		DisplayName:  "前端外壳",
		Description:  "提供奇胜工作台和设置页面",
		ConfigSchema: proto.CloneOf(configSchema),
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
			{ServiceName: shellv1.ShellService_ServiceDesc.ServiceName},
		},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
		},
		Http: &kernelv1.HTTPManifest{Enabled: true, PublicPaths: publicPaths},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	var cfg config
	if err := host.Config(&cfg); err != nil {
		return err
	}
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	client := kernelv1.NewPluginServiceClient(conn)
	contributions, err := readWebContributions(ctx, client, cfg.HomeRoute)
	if err != nil {
		return err
	}
	index, web, err := loadFrontend(contributions)
	if errors.Is(err, fs.ErrNotExist) {
		index, err = fs.ReadFile(site, "site/unbuilt.html")
	}
	if err != nil {
		return fmt.Errorf("读取前端外壳入口: %w", err)
	}
	var page *template.Template
	if index != nil {
		page, err = parseSitePage(index)
		if err != nil {
			return err
		}
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return err
	}
	logger := host.Logger()
	mux := http.NewServeMux()
	theme := themePreferenceHandler{repo: repository{db: db}, logger: logger}
	mux.Handle("/api/shell", theme)
	mux.Handle("/api/shell/", theme)
	mux.Handle(entryPath, siteHandler{page: page, web: web, logger: logger})
	httpx.RegisterRouteProvider(host, mux)
	shellv1.RegisterShellServiceServer(host, shellService{})
	return nil
}

func parseSitePage(index []byte) (*template.Template, error) {
	page, err := template.New("index").Parse(string(index))
	if err != nil {
		return nil, fmt.Errorf("解析前端外壳入口: %w", err)
	}
	return page, nil
}

func loadEmbeddedFrontend(contributions *shellv1.WebContributions) ([]byte, *siteContributions, error) {
	index, err := fs.ReadFile(site, "site/dist/index.html")
	if err != nil {
		return nil, nil, err
	}
	imports, err := readSharedModules()
	if err != nil {
		return nil, nil, err
	}
	web, err := encodeSiteContributions(contributions, imports)
	return index, web, err
}
