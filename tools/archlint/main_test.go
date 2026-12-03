package main

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestReportsViolationInImportCycle(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "archlint.exe")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("构建检查器失败：%v\n%s", err, output)
	}
	cmd := exec.CommandContext(t.Context(), binary, "./...")
	cmd.Dir = filepath.Join(analysistest.TestData(), "cycle")
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-tags=e2e", "GOWORK=off")
	output, err := cmd.CombinedOutput()
	want := "内核、SDK 和工具层不得导入插件包：" + modulePath + "/sdk 导入了 " + modulePath + "/plugins/server"
	if err == nil || !strings.Contains(string(output), want) {
		t.Fatalf("检查器应在导入成环时报出违规规则并失败，实际为 %v\n%s", err, output)
	}
}

func TestDependencyRules(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), analyzer, modulePath+"/...")
}

func TestNewPluginIsChecked(t *testing.T) {
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		modulePath + "/plugins/server/listener/listener.go": "package listener\n",
		modulePath + "/plugins/reminders/reminders.go": `package reminders

import _ "github.com/Mr-zj388/qisheng/plugins/server/listener" // want "插件不得导入其他插件的包，应通过生成的契约调用：github[.]com/Mr-zj388/qisheng/plugins/reminders 导入了 github[.]com/Mr-zj388/qisheng/plugins/server/listener"
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	analysistest.Run(t, dir, analyzer, modulePath+"/plugins/...")
}
