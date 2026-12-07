package plugintest

import (
	"context"

	egressv1 "github.com/Mr-zj388/qisheng/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk"
)

// NewEgress 为测试中的所有出网请求选择直连。
func NewEgress() sdk.Plugin { return egressPlugin{} }

type egressPlugin struct{}

func (egressPlugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "egress", Version: "0.0.0", DisplayName: "测试出网",
		Provides: []*kernelv1.ServiceProvision{{ServiceName: egressv1.EgressService_ServiceDesc.ServiceName}},
	}
}

func (egressPlugin) Start(_ context.Context, host sdk.Host) error {
	egressv1.RegisterEgressServiceServer(host, egressServer{})
	return nil
}

type egressServer struct {
	egressv1.UnimplementedEgressServiceServer
}

func (egressServer) ResolveRoute(context.Context, *egressv1.ResolveRouteRequest) (*egressv1.ResolveRouteResponse, error) {
	return &egressv1.ResolveRouteResponse{}, nil
}
