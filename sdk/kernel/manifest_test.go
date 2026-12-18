package kernel_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"provider": declarationProvider,
		"consumer": declarationConsumer,
		"list": func(json.RawMessage) (sdk.Plugin, error) {
			return testPlugin{
				id: "observer", provides: []string{probeService}, dependencies: []string{pluginService},
				start: func(_ context.Context, host sdk.Host) error {
					conn, err := host.Dependency(pluginService)
					if err != nil {
						return err
					}
					testv1.RegisterProbeServiceServer(host, listProbe{client: kernelv1.NewPluginServiceClient(conn)})
					return nil
				},
			}, nil
		},
	})
}

func declarationProvider(raw json.RawMessage) (sdk.Plugin, error) {
	provision := new(kernelv1.ServiceProvision)
	if err := protojson.Unmarshal(raw, provision); err != nil {
		return nil, err
	}
	return testPlugin{
		id: "provider", provisions: []*kernelv1.ServiceProvision{provision},
		// 让消费方在提供方修改原始消息后再读清单。
		provides: []string{probeService},
		start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterProbeServiceServer(host, probe{})
			testv1.RegisterProbeExtensionServiceServer(host, extension{id: "provider"})
			delete(provision.GetDeclaration().GetFields(), "items")
			return nil
		},
	}, nil
}

func declarationConsumer(raw json.RawMessage) (sdk.Plugin, error) {
	var want *structpb.Struct
	if err := json.Unmarshal(raw, &want); err != nil {
		return nil, err
	}
	return testPlugin{
		id: "consumer", dependencies: []string{probeService, extensionService, pluginService},
		start: func(ctx context.Context, host sdk.Host) error {
			providers, err := host.Providers(extensionService)
			if err != nil || len(providers) != 1 {
				return fmt.Errorf("应有一个扩展点提供方，实际 %v，错误 %v", providers, err)
			}
			conn, err := host.Dependency(pluginService)
			if err != nil {
				return err
			}
			client := kernelv1.NewPluginServiceClient(conn)
			req := &kernelv1.GetPluginManifestRequest{PluginId: providers[0].PluginID}
			for range 2 {
				resp, err := client.GetPluginManifest(ctx, req)
				if err != nil {
					return err
				}
				items := resp.GetManifest().GetProvides()
				index := slices.IndexFunc(items, func(item *kernelv1.ServiceProvision) bool {
					return item.GetServiceName() == extensionService
				})
				if index < 0 || !proto.Equal(items[index].GetDeclaration(), want) {
					return fmt.Errorf("扩展点声明应为 %v，实际清单为 %v", want, resp.GetManifest())
				}
				// 修改查询响应的嵌套值后，再次查询仍应返回原声明。
				if values := items[index].GetDeclaration().GetFields()["items"].GetListValue(); values != nil {
					values.Values[0] = structpb.NewNullValue()
				}
			}
			_, err = client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
			return err
		},
	}, nil
}

func TestExtensionDeclaration(t *testing.T) {
	for _, tc := range []struct {
		name        string
		declaration map[string]any
	}{
		{"嵌套声明", map[string]any{"items": []any{map[string]any{"名称": "示例"}, 1.25, false, nil}}},
		{"空声明", map[string]any{}},
		{"未设声明", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := map[string]any{"serviceName": extensionService}
			if tc.declaration != nil {
				entry["declaration"] = tc.declaration
			}
			if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"provider", "consumer"}},
				plugintest.WithHelper("provider", entry), plugintest.WithHelper("consumer", tc.declaration)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExtensionDeclarationSize(t *testing.T) {
	for _, size := range []int{65536, 65537, 4194328} {
		t.Run(fmt.Sprintf("%d字节", size), func(t *testing.T) {
			// 扣除键、标签和变长编码的开销，使声明恰好命中边界。
			payload := strings.Repeat("a", size)
			declaration := &structpb.Struct{Fields: map[string]*structpb.Value{"x": structpb.NewStringValue(payload)}}
			overhead := proto.Size(declaration) - size
			declaration.Fields["x"] = structpb.NewStringValue(payload[overhead:])
			if got := proto.Size(declaration); got != size {
				t.Fatalf("测试声明应为 %d 字节，实际 %d", size, got)
			}
			entry := &kernelv1.ServiceProvision{ServiceName: extensionService, Declaration: declaration}
			err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"provider", "consumer"}},
				plugintest.WithHelper("provider", entry), plugintest.WithHelper("consumer", declaration))
			if size == 65536 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			for _, detail := range []string{"provider", extensionService, "declaration", fmt.Sprint(size), "65536"} {
				if err == nil || !strings.Contains(err.Error(), detail) {
					t.Fatalf("应在清单校验时拒绝超限声明，错误应含 %q，实际 %v", detail, err)
				}
			}
		})
	}
}

type listProbe struct {
	testv1.UnimplementedProbeServiceServer
	client kernelv1.PluginServiceClient
}

func (p listProbe) Exchange(ctx context.Context, _ *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	list, err := p.client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
	if err != nil {
		return nil, err
	}
	payload, err := proto.Marshal(list)
	return &testv1.ExchangeResponse{Payload: payload}, err
}

func TestExtensionDeclarationsMustFitPluginList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		length int
		reject bool
	}{
		{"仅清单即超限", 65520, true},
		{"计入配置阶段状态后超限", 65400, true},
		{"计入加载和运行记录后超限", 65300, true},
		{"贴近上限", 65240, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			declaration, err := structpb.NewStruct(map[string]any{"x": strings.Repeat("a", tc.length)})
			if err != nil {
				t.Fatal(err)
			}
			var caller testv1.ProbeServiceClient
			plugins := []sdk.Plugin{probeCaller(&caller), plugintest.WithHelper("list", nil)}
			for i := range 64 {
				id := fmt.Sprintf("provider%d", i)
				plugins = append(plugins, testPlugin{
					id: id, provisions: []*kernelv1.ServiceProvision{{ServiceName: extensionService, Declaration: declaration}},
					start: func(_ context.Context, host sdk.Host) error {
						testv1.RegisterProbeExtensionServiceServer(host, extension{id: id})
						return nil
					},
				})
			}
			err = plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"observer", "caller"}}, plugins...)
			if tc.reject {
				if err == nil {
					_, err = caller.Exchange(t.Context(), &testv1.ExchangeRequest{})
					t.Fatalf("应在加载期拒绝超限组合，实际首次查询错误为 %v", err)
				}
				if !strings.Contains(err.Error(), "ListPlugins") || !strings.Contains(err.Error(), "4194304") {
					t.Fatalf("应在加载期拒绝超限组合，实际 %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// 由测试端在启动完成后触发消费方首次查询，确保状态历史和 PID 已写入。
			resp, err := caller.Exchange(t.Context(), &testv1.ExchangeRequest{})
			if err != nil {
				t.Fatal(err)
			}
			list := new(kernelv1.ListPluginsResponse)
			if err := proto.Unmarshal(resp.GetPayload(), list); err != nil {
				t.Fatal(err)
			}
			if len(list.GetPlugins()) != len(plugins) || len(resp.GetPayload()) < (4<<20)-(4<<10) {
				t.Fatalf("应读回接近 4 MiB 的完整列表，实际 %d 个插件、%d 字节", len(list.GetPlugins()), len(resp.GetPayload()))
			}
			t.Logf("首次查询返回 %d 个插件、%d 字节", len(list.GetPlugins()), len(resp.GetPayload()))
			observer := assertPluginState(t, list, "observer", running)
			if (observer.GetPid() != 0) != (os.Getenv("QISHENG_PLUGIN_MODE") == "out_of_process") {
				t.Fatalf("消费方 PID 与运行方式不符: %d", observer.GetPid())
			}
		})
	}
}
