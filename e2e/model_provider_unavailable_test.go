//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

func TestModelProviderUnavailableWhileOpeningChat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream := &reliabilityProvider{respond: func(attempt int32, stream modelsv1.Provider_ChatServer) error {
			if attempt <= 2 {
				return sendModelResult(stream, nil)
			}
			return sendModelResult(stream, &commonv1.RunError{Code: "MODEL_SERVER_ERROR", Retryable: true})
		}}
		modelPlugin := &modelWithRPCFailure{Plugin: models.New("test")}
		api, _ := launchReliabilityPlugins(t, upstream, t.TempDir(), reliabilityOptions{modelPlugin: modelPlugin})
		model := api.register(t, "")
		modelPlugin.failNext.Store(true)
		path, _ := api.ask(t)
		synctest.Wait()
		retry := api.get(t, path).GetActiveRetry()
		if failure := retry.GetError(); failure.GetCode() != "MODEL_TRANSPORT_ERROR" ||
			!failure.GetRetryable() || failure.GetHasOutput() || upstream.requests.Load() != 0 {
			t.Fatalf("模型提供方的建流故障应进入重试且未发出上游请求：%v", retry)
		}
		time.Sleep(time.Duration(retry.GetDelayMs()) * time.Millisecond)
		synctest.Wait()
		if got := api.get(t, path).GetLastRun().GetStatus(); got != commonv1.RunStatus_RUN_STATUS_COMPLETED ||
			upstream.requests.Load() != 2 || upstream.titleRequests.Load() != 1 {
			t.Fatalf("预期重试成功并随后请求标题，终态 %v，上游请求 %d 次（标题 %d 次）", got, upstream.requests.Load(), upstream.titleRequests.Load())
		}

		for range 5 {
			if result := api.chat(t.Context(), model); result.GetError().GetCode() != "MODEL_SERVER_ERROR" {
				t.Fatalf("预期收到上游暂时失败：%v", result)
			}
		}
		api.assertCircuitState(t, modelsv1.CircuitState_CIRCUIT_STATE_OPEN)
		time.Sleep(30 * time.Second)
		api.assertCircuitState(t, modelsv1.CircuitState_CIRCUIT_STATE_PROBE_READY)
		modelPlugin.failNext.Store(true)
		probe := api.chat(t.Context(), model)
		if failure := probe.GetError(); failure.GetCode() != "MODEL_TRANSPORT_ERROR" || !failure.GetRetryable() {
			t.Fatalf("试探建流时的提供方不可用应为可重试失败：%v", probe)
		}
		api.assertCircuitState(t, modelsv1.CircuitState_CIRCUIT_STATE_OPEN)
		if result := api.chat(t.Context(), model); result.GetError().GetCode() != "MODEL_CIRCUIT_OPEN" ||
			upstream.requests.Load() != 7 {
			t.Fatalf("试探失败后应重新冷却，系统请求不应抵达上游：%v", result)
		}
	})
}

// Describe 照常通过真实连接，Chat 建流时模拟内核已撤下该连接所绑定的提供方。
type modelWithRPCFailure struct {
	sdk.Plugin
	failNext atomic.Bool
}

func (p *modelWithRPCFailure) Start(ctx context.Context, host sdk.Host) error {
	return p.Plugin.Start(ctx, failingProviderHost{Host: host, failNext: &p.failNext})
}

type failingProviderHost struct {
	sdk.Host
	failNext *atomic.Bool
}

func (h failingProviderHost) Providers(service string) ([]sdk.Provider, error) {
	providers, err := h.Host.Providers(service)
	if err != nil || service != modelsv1.Provider_ServiceDesc.ServiceName {
		return providers, err
	}
	for i := range providers {
		providers[i].Conn = unavailableProviderConn{ClientConnInterface: providers[i].Conn, failNext: h.failNext}
	}
	return providers, nil
}

type unavailableProviderConn struct {
	grpc.ClientConnInterface
	failNext *atomic.Bool
}

func (c unavailableProviderConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	if c.failNext.Swap(false) {
		return nil, errs.New("SERVICE_UNAVAILABLE", http.StatusServiceUnavailable, codes.Unavailable, "提供方已卸载").GRPCStatus().Err()
	}
	return c.ClientConnInterface.NewStream(ctx, desc, method, opts...)
}
