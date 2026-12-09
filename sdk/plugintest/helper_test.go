package plugintest

import (
	"strings"
	"testing"

	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
)

func TestParallelPluginHelpers(t *testing.T) {
	t.Parallel()
	for _, id := range []string{"first", "second"} {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			caller := &serviceCaller{id: id, service: egressv1.EgressService_ServiceDesc.ServiceName}
			if err := Start(t, Options{CriticalPluginIDs: []string{"egress", id}},
				WithHelper("plugintest/egress", nil), caller); err != nil {
				t.Fatal(err)
			}
			client := egressv1.NewEgressServiceClient(caller.connection(t))
			response, err := client.ResolveRoute(t.Context(), &egressv1.ResolveRouteRequest{Url: "https://origin.test"})
			if err != nil || response == nil || response.GetProxyUrl() != "" {
				t.Fatalf("替身应选择直连，实际路由 %v，错误 %v", response, err)
			}
		})
	}
}

func TestStartRejectsUnknownPluginMode(t *testing.T) {
	t.Setenv("QISHENG_PLUGIN_MODE", "typo")
	err := Start(t, Options{}, NewEgress())
	if err == nil || !strings.Contains(err.Error(), "QISHENG_PLUGIN_MODE") {
		t.Fatalf("应报告不支持的运行方式，实际为 %v", err)
	}
}

func TestStartRejectsUnknownHelperFactory(t *testing.T) {
	for _, mode := range []string{"in_process", "out_of_process"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("QISHENG_PLUGIN_MODE", mode)
			err := Start(t, Options{}, WithHelper("missing", nil))
			if err == nil || !strings.Contains(err.Error(), `工厂 "missing" 未通过 RunHelperMain 登记`) {
				t.Fatalf("应报告缺少已登记的工厂，实际为 %v", err)
			}
		})
	}
}
