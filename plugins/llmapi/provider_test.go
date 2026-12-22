package llmapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"llmapi": func(json.RawMessage) (sdk.Plugin, error) { return llmapi.New("0.0.0"), nil },
	})
}

type providerCaller struct{ host sdk.Host }

func (*providerCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "providercaller", Version: "0.0.0",
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: modelsv1.Provider_ServiceDesc.ServiceName}},
	}
}

func (c *providerCaller) Start(_ context.Context, host sdk.Host) error {
	c.host = host
	return nil
}

func TestProviderDescribesProtocolAndStreamsChat(t *testing.T) {
	fake, err := fakemodel.New(fakemodel.Script{Models: []string{"demo"}, Responses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Text: "你好"}, {Text: "奇胜"}}, FinishReason: "stop"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(fake)
	t.Cleanup(upstream.Close)
	caller := &providerCaller{}
	options := plugintest.Options{CriticalPluginIDs: []string{"egress", "llmapi", "providercaller"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), plugintest.NewEgress(), plugintest.WithHelper("llmapi", nil), caller); err != nil {
		t.Fatal(err)
	}
	providers, err := caller.host.Providers(modelsv1.Provider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 || providers[0].PluginID != "llmapi" {
		t.Fatalf("发现模型协议提供方：%v，%v", providers, err)
	}
	client := modelsv1.NewProviderClient(providers[0].Conn)
	const protocol = modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS
	info, err := client.Describe(t.Context(), &modelsv1.DescribeRequest{})
	if err != nil || !slices.Contains(info.GetProtocols(), protocol) {
		t.Fatalf("提供方未声明 Chat Completions 协议：%v，%v", info, err)
	}
	stream, err := client.Chat(t.Context(), &modelsv1.ProviderChatRequest{
		Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{BaseUrl: upstream.URL, Protocol: protocol}},
		Chat:     &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var deltas []string
	var finished *commonv1.RunFinished
	for {
		response, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil || finished != nil {
			t.Fatalf("读取模型事件：%v，%v", response, err)
		}
		if delta := response.GetEvent().GetItemDelta(); delta != nil {
			deltas = append(deltas, delta.GetText())
		}
		finished = response.GetEvent().GetRunFinished()
	}
	if !slices.Equal(deltas, []string{"你好", "奇胜"}) || finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
		t.Fatalf("模型应按顺序推送增量并正常结束：%v，%v", deltas, finished)
	}
}
