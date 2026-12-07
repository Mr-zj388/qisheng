package kernel_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/types/known/structpb"
)

type probeConnectionConfig struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

type probeConfig struct {
	Connection probeConnectionConfig `json:"connection"`
	Tags       []string              `json:"tags"`
	Enabled    bool                  `json:"enabled"`
}

func TestPluginReadsMergedConfig(t *testing.T) {
	options := plugintest.Options{
		ProfileConfig: parseTestConfig(t, `
probe:
  connection: {host: localhost}
  tags: [default, backup]
  enabled: true
`),
		UserConfig: parseTestConfig(t, `
probe:
  connection: {port: 8080}
  tags: []
  enabled: false
`),
	}
	var got probeConfig
	var startupHost sdk.Host
	plugin := testPlugin{id: "probe", configSchema: probeSchema(t), start: func(_ context.Context, host sdk.Host) error {
		startupHost = host
		return host.Config(&got)
	}}
	var client kernelv1.PluginServiceClient
	if err := plugintest.Start(t, options, plugin, pluginObserver(&client)); err != nil {
		t.Fatal(err)
	}
	assertPluginState(t, supervisionList(t, client), "probe", running)
	want := probeConfig{Connection: probeConnectionConfig{Host: "localhost", Port: 8080}, Tags: []string{}, Enabled: false}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("插件读到 %+v，期望 %+v", got, want)
	}
	if err := startupHost.Config(&probeConfig{}); err == nil {
		t.Error("插件运行中不应再从宿主读取配置")
	}
}

func TestInvalidPluginConfigIsIsolatedWithoutRestart(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config string
		path   string
	}{
		{"字段类型错误", "{connection: {host: localhost, port: invalid}, tags: [], enabled: true}", "/properties/connection/properties/port"},
		{"字段缺失", "{connection: {host: localhost}, tags: [], enabled: true}", "/properties/connection"},
		{"未知字段", "{connection: {host: localhost, port: 8080}, tags: [], enabled: true, typo: 1}", "typo"},
		{"整个配置为空值", "null", "object"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var client kernelv1.PluginServiceClient
				provider := testPlugin{id: "provider", configSchema: probeSchema(t), provides: []string{probeService}, start: unexpectedStart}
				consumer := testPlugin{id: "consumer", dependencies: []string{probeService}, start: unexpectedStart}
				options := plugintest.Options{UserConfig: parseTestConfig(t, "provider: "+tc.config)}
				if err := plugintest.Start(t, options, provider, consumer, pluginObserver(&client)); err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				list := supervisionList(t, client)
				changes := assertPluginState(t, list, "provider", failed).GetStateChanges()
				assertHistory(t, changes, waiting, failed)
				reason := changes[len(changes)-1].GetReason()
				if !strings.Contains(reason, "plugins.provider") || !strings.Contains(reason, tc.path) {
					t.Errorf("失败原因应指出插件和字段 %q，实际为 %q", tc.path, reason)
				}
				assertPluginState(t, list, "consumer", waiting)
				assertPluginState(t, list, "observer", running)
			})
		})
	}
}

func parseTestConfig(t *testing.T, content string) map[string]yaml.Node {
	t.Helper()
	var config map[string]yaml.Node
	if err := yaml.Load([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	return config
}

func probeSchema(t *testing.T) *structpb.Struct {
	t.Helper()
	schema, err := jsonschema.For[probeConfig](nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := sdk.ConfigSchema(schema)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
