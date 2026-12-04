package egress

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"strings"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/gen/go/secrets/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

//go:embed migrations
var migrations embed.FS

// 保留占位文件，使未构建前端时也能编译 Go 程序。
//
//go:embed all:site
var site embed.FS

const assetPrefix = "/plugins/egress/"
const passwordName = "proxy/password"

type plugin struct{ version string }

// New 创建提供全局出网策略与网络设置的插件。
func New(version string) sdk.Plugin {
	return &plugin{version: version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	web := &kernelv1.WebManifest{
		Settings: []*kernelv1.WebSettingsSection{{Id: "network", Label: "网络", ExportName: "NetworkSettings"}},
	}
	entries, _ := fs.Glob(site, "site/dist/assets/index-*.js")
	if len(entries) == 1 {
		web.Entry = assetPrefix + strings.TrimPrefix(entries[0], "site/dist/")
	}
	web.Entry = frontendEntry(web.Entry)
	return &kernelv1.Manifest{
		Id:          "egress",
		Version:     p.version,
		DisplayName: "出网",
		Description: "解析出网路由并管理全局网络设置",
		Http:        &kernelv1.HTTPManifest{Enabled: true},
		Web:         web,
		Permissions: &kernelv1.Permissions{SecretNames: []string{passwordName}},
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: egressv1.EgressService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: secretsv1.SecretService_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(secretsv1.SecretService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得密钥服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开出网设置数据库: %w", err)
	}
	h := &handler{
		service: &service{db: db, secrets: secretsv1.NewSecretServiceClient(conn), system: environmentProxy{}},
		logger:  host.Logger(),
	}
	egressv1.RegisterEgressServiceServer(host, h)
	httpx.RegisterRouteProvider(host, h)
	return nil
}
