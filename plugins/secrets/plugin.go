package secrets

import (
	"context"
	"embed"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

//go:embed migrations
var migrations embed.FS

type plugin struct {
	version string
}

// New 创建提供插件专属密钥的插件。
func New(version string) sdk.Plugin {
	return &plugin{version: version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "secrets",
		Version:     p.version,
		DisplayName: "密钥",
		Description: "加密保存插件清单中声明的密钥",
		Provides:    []*kernelv1.ServiceProvision{{ServiceName: secretsv1.SecretService_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	plugins, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得内核插件服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开密钥数据库: %w", err)
	}
	secretsv1.RegisterSecretServiceServer(host, &handler{
		service: service{plugins: kernelv1.NewPluginServiceClient(plugins), repo: repository{db: db}},
	})
	return nil
}
