// Package modeltest ??????????????????????????
package modeltest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

type Caller struct {
	host   sdk.Host
	client modelsv1.ModelServiceClient
}

func (*Caller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "server", Version: "0.0.0", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
	}
}

func (c *Caller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.host, c.client = host, modelsv1.NewModelServiceClient(conn)
	return nil
}

func (c *Caller) Register(t *testing.T, baseURL string) *commonv1.ModelRef {
	t.Helper()
	route := c.Route(t, "models")
	ctx := c.UserContext(t.Context())
	payload := fmt.Sprintf(`{"name":"契约假模型","baseUrl":%q,"modelId":"demo","apiKey":"test-only-key","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS"}`, baseURL)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/models/providers", strings.NewReader(payload))
	w := httptest.NewRecorder()
	route.ServeHTTP(w, req)
	if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "test-only-key") {
		t.Fatalf("登记测试模型失败：HTTP %d %s", w.Code, w.Body)
	}
	ref, err := c.client.GetDefaultModel(ctx, &modelsv1.GetDefaultModelRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return ref.GetModel().GetRef()
}

// UserContext 模拟来自 CLI 的用户入口授权。
func (c *Caller) UserContext(ctx context.Context) context.Context {
	return c.host.WithRequester(ctx, &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_CLI,
	})
}

// Route 经真实内核提供指定插件的 HTTP 隧道入口。
func (c *Caller) Route(t *testing.T, pluginID string) http.Handler {
	t.Helper()
	providers, err := c.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range providers {
		if provider.PluginID == pluginID {
			return httpx.RouteHandler(serverv1.NewRouteProviderClient(provider.Conn), c.host.Logger())
		}
	}
	t.Fatalf("插件 %s 未登记 HTTP 接口", pluginID)
	return nil
}

func (c *Caller) Chat(t *testing.T, request *modelsv1.ChatRequest) (*commonv1.RunFinished, []*commonv1.ConversationItem) {
	t.Helper()
	stream, err := c.client.Chat(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	var finished *commonv1.RunFinished
	var items []*commonv1.ConversationItem
	for {
		response, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if event := response.GetEvent().GetRunFinished(); event != nil {
			finished = event
		}
		if item := response.GetEvent().GetItemCompleted(); item != nil {
			items = append(items, item)
		}
	}
	if finished == nil {
		t.Fatal("模型流缺少结束事件")
	}
	return finished, items
}
