// Package modeltest ??????????????????????????
package modeltest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

type Caller struct {
	host    sdk.Host
	Models  modelsv1.ModelServiceClient
	Storage storagev1.StorageServiceClient
}

func (*Caller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "server", Version: "0.0.0", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
	}
}

func (c *Caller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.host, c.Models = host, modelsv1.NewModelServiceClient(conn)
	conn, err = host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.Storage = storagev1.NewStorageServiceClient(conn)
	return nil
}

// Image 把附件存入调用方自己的目录，签发只允许 models 读取的根句柄。
func (c *Caller) Image(t *testing.T, data []byte) *modelsv1.ImageHandle {
	t.Helper()
	paths, err := c.Storage.GetPaths(t.Context(), &storagev1.GetPathsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	store, err := filestore.Open(paths.GetFilesDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	hash, err := store.Put(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := c.Storage.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "models"})
	if err != nil {
		t.Fatal(err)
	}
	return &modelsv1.ImageHandle{Handle: grant.GetHandle(), MimeType: "image/png", SizeBytes: grant.GetSizeBytes()}
}

// SetCapabilities 经模型设置接口更改本次测试的能力及兼容开关。
func (c *Caller) SetCapabilities(t *testing.T, ref *commonv1.ModelRef, vision, tools bool, compat string) {
	t.Helper()
	path := "/api/models/providers/" + ref.GetProviderId() + "/models?modelId=" + ref.GetModelId()
	body := fmt.Sprintf(`{"name":"测试模型","isEnabled":true,"capabilityOverrides":{"supportsImageInput":%t,"supportsTools":%t},"compatibility":%s}`, vision, tools, compat)
	req := httptest.NewRequestWithContext(c.UserContext(t.Context()), http.MethodPut, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	c.Route(t, "models").ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("配置能力：HTTP %d %s", w.Code, w.Body)
	}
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
	ref, err := c.Models.GetDefaultModel(ctx, &modelsv1.GetDefaultModelRequest{})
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
	stream, err := c.Models.Chat(t.Context(), request)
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
