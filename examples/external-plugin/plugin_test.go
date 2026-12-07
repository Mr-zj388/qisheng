package externalplugin_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/proto"
)

type sampleProvider struct{}

func (sampleProvider) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "sampleext",
		DisplayName: "示例外部插件",
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: testv1.ProbeService_ServiceDesc.ServiceName},
		},
	}
}

func (sampleProvider) Start(_ context.Context, host sdk.Host) error {
	testv1.RegisterProbeServiceServer(host, sampleHandler{host: host})
	return nil
}

type sampleHandler struct {
	testv1.UnimplementedProbeServiceServer
	host sdk.Host
}

func (h sampleHandler) Exchange(ctx context.Context, _ *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	retained, release := h.host.RetainRequester(ctx, time.Second)
	defer release()
	return &testv1.ExchangeResponse{
		CallerId:  sdk.CallerID(ctx),
		Requester: sdk.Requester(retained),
	}, nil
}

type sampleCaller struct {
	host   *sdk.Host
	client *testv1.ProbeServiceClient
}

func (c sampleCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "samplecaller",
		DisplayName: "示例调用插件",
		Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: testv1.ProbeService_ServiceDesc.ServiceName},
		},
	}
}

func (c sampleCaller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(testv1.ProbeService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	*c.host = host
	*c.client = testv1.NewProbeServiceClient(conn)
	return nil
}

func TestExternalPluginRunsWithPlatformModuleOnly(t *testing.T) {
	var host sdk.Host
	var client testv1.ProbeServiceClient
	if err := plugintest.Start(t, plugintest.Options{}, sampleProvider{}, sampleCaller{host: &host, client: &client}); err != nil {
		t.Fatal(err)
	}
	want := &commonv1.Requester{
		Kind:   commonv1.RequesterKind_REQUESTER_KIND_USER,
		Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	}
	resp, err := client.Exchange(host.WithRequester(t.Context(), want), &testv1.ExchangeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.GetCallerId() != "samplecaller" {
		t.Fatalf("调用方应为 samplecaller，实际为 %q", resp.GetCallerId())
	}
	if !proto.Equal(resp.GetRequester(), want) {
		t.Fatalf("请求者应为 %v，实际为 %v", want, resp.GetRequester())
	}
}

func TestPlatformModuleHasNoAppOrWailsDependencies(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "sdk", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, forbidden := range []string{
		"github.com/wailsapp/wails",
		"github.com/wailsapp/go-webview2",
		"github.com/spf13/cobra",
		"\tgithub.com/Mr-zj388/qisheng ",
	} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("平台模块 sdk/go.mod 不得依赖 %q：\n%s", forbidden, text)
		}
	}
}
