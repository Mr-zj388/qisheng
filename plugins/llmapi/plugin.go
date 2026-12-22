package llmapi

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/egress"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
)

type plugin struct{ version string }

// New 创建通用模型协议提供方。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "llmapi", Version: p.version, DisplayName: "模型协议", Description: "经出网客户端调用模型服务",
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: modelsv1.Provider_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: egressv1.EgressService_ServiceDesc.ServiceName}, {ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
	}
}

func (p *plugin) Start(_ context.Context, host sdk.Host) error {
	client, err := egress.NewClient(host)
	if err != nil {
		return err
	}
	// 模型服务地址由用户登记。重定向可能把请求正文交给未登记的地址。
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得图片存储服务: %w", err)
	}
	modelsv1.RegisterProviderServer(host, &handler{
		client: client, storage: storage.NewClient(storagev1.NewStorageServiceClient(conn), host.Logger()),
	})
	return nil
}
