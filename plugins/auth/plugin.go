package auth

import (
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

//go:embed migrations
var migrations embed.FS

type plugin struct {
	version string
	now     func() time.Time
}

// New 创建登录插件。now 提供签发、兑换和校验所用的时间。
func New(version string, now func() time.Time) sdk.Plugin {
	return &plugin{version: version, now: now}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "auth",
		Version:     p.version,
		DisplayName: "登录",
		Description: "签发一次性登录令牌并校验登录会话",
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: authv1.LoginTokenService_ServiceDesc.ServiceName},
			{ServiceName: authv1.LoginSessionService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
		Http:         &kernelv1.HTTPManifest{Enabled: true, LocalSocketPaths: []string{"/api/auth/login-token"}},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开登录数据库: %w", err)
	}
	h := &handler{repo: repository{db: db}, now: p.now}
	authv1.RegisterLoginTokenServiceServer(host, h)
	authv1.RegisterLoginSessionServiceServer(host, h)
	httpx.RegisterRouteProvider(host, loginTokenHandler{issuer: h, logger: host.Logger()})
	return nil
}
