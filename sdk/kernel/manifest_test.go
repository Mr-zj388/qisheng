package kernel_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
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
			return nil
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
