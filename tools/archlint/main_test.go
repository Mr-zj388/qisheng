package main

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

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
