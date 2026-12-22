package models

import (
	"context"
	"embed"
	"fmt"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
)

//go:embed migrations
var migrations embed.FS

//go:embed all:site
var site embed.FS

const secretPrefix = "providers/"

type plugin struct{ version string }

// New 创建模型登记与调用插件。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "models", Version: p.version, DisplayName: "模型服务", Description: "登记模型服务并选择对话模型",
		Http: &kernelv1.HTTPManifest{Enabled: true},
		Web: &kernelv1.WebManifest{
			Entry:    frontend.Entry("models", site),
			Settings: []*kernelv1.WebSettingsSection{{Id: "model-services", Label: "模型服务", ExportName: "ModelSettings"}},
		},
		Permissions: &kernelv1.Permissions{SecretNamePrefixes: []string{secretPrefix}},
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: secretsv1.SecretService_ServiceDesc.ServiceName},
			{ServiceName: modelsv1.Provider_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(secretsv1.SecretService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得模型密钥服务: %w", err)
	}
	storageConn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得文件存储服务: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开模型数据库: %w", err)
	}
	h := &handler{service: &service{
		db: db, storage: storage.NewClient(storagev1.NewStorageServiceClient(storageConn), host.Logger()),
		secrets: secretsv1.NewSecretServiceClient(conn), host: host,
	}}
	modelsv1.RegisterModelServiceServer(host, h)
	httpx.RegisterRouteProvider(host, h)
	return nil
}
