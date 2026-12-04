package egress

import (
	"context"
	"embed"
	"fmt"
	"time"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/gen/go/secrets/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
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

type plugin struct {
	version    string
	readConfig func() (SystemProxyConfig, error)
	now        func() time.Time
}

// New 创建提供全局出网策略与网络设置的插件。
func New(version string) sdk.Plugin {
	return NewWithSystemProxy(version, readSystemProxyConfig, time.Now)
}

// NewWithSystemProxy 创建使用指定系统配置读取器和缓存时钟的出网插件。
// 读取器可能由并发请求调用，必须返回当前用户代理设置的独立快照。
func NewWithSystemProxy(version string, readConfig func() (SystemProxyConfig, error), now func() time.Time) sdk.Plugin {
	return &plugin{version: version, readConfig: readConfig, now: now}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	const id = "egress"
	web := &kernelv1.WebManifest{
		Entry:    frontend.Entry(id, site),
		Settings: []*kernelv1.WebSettingsSection{{Id: "network", Label: "网络", ExportName: "NetworkSettings"}},
	}
	return &kernelv1.Manifest{
		Id:          id,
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
	logger := host.Logger()
	s := &service{
		db: db, secrets: secretsv1.NewSecretServiceClient(conn), readSystemProxy: p.readConfig,
		system: cachedSystemProxy{
			source: platformProxy{readConfig: p.readConfig},
			now:    p.now, logger: logger, results: make(map[proxyOrigin]systemProxyResult),
		},
	}
	h := &handler{service: s, logger: logger}
	egressv1.RegisterEgressServiceServer(host, h)
	httpx.RegisterRouteProvider(host, h)
	return nil
}
