package plugintest

import (
	"strings"
	"testing"
)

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
