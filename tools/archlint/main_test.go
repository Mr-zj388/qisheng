package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func buildArchlint(t *testing.T) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "archlint.exe")
	if output, err := exec.CommandContext(t.Context(), "go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("构建检查器失败：%v\n%s", err, output)
	}
	return binary
}

func TestReportsViolationInImportCycle(t *testing.T) {
	binary := buildArchlint(t)
	cmd := exec.CommandContext(t.Context(), binary, "./...")
	cmd.Dir = filepath.Join(analysistest.TestData(), "cycle")
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-tags=e2e", "GOWORK=off")
	output, err := cmd.CombinedOutput()
	want := "内核、SDK 和工具层不得导入插件包：" + modulePath + "/sdk 导入了 " + modulePath + "/plugins/server"
	if err == nil || !strings.Contains(string(output), want) {
		t.Fatalf("检查器应在导入成环时报出违规规则并失败，实际为 %v\n%s", err, output)
	}
}

func TestPluginLayerDirectories(t *testing.T) {
	binary := buildArchlint(t)
	repository := filepath.Join("..", "..")
	cmd := exec.CommandContext(t.Context(), binary, "check-plugin-layers")
	cmd.Dir = repository
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("现有插件目录应与登记表一致：%v\n%s", err, output)
	}

	dir := t.TempDir()
	entries, err := os.ReadDir(filepath.Join(repository, "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "agents" {
			continue
		}
		if err := os.MkdirAll(filepath.Join(dir, "plugins", entry.Name()), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "plugins", "undocumented"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd = exec.CommandContext(t.Context(), binary, "check-plugin-layers")
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	for _, want := range []string{
		"plugins/undocumented 未登记，请在 tools/archlint/plugin_layers.go 的 pluginLayers 表中登记为 framework 或 business",
		"plugins/agents 不存在，请删除 tools/archlint/plugin_layers.go 的 pluginLayers 表中的相应登记",
	} {
		if err == nil || !strings.Contains(string(output), want) {
			t.Fatalf("登记表与目录不符时应失败并报出 %q，实际为 %v\n%s", want, err, output)
		}
	}
}

func TestInvalidPluginLayers(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "agents"), 0o755); err != nil {
		t.Fatal(err)
	}
	var zero pluginLayer
	for _, layer := range []pluginLayer{zero, 99} {
		err := checkPluginLayers(dir, map[string]pluginLayer{"agents": layer})
		want := "plugins/agents 的分层登记无效，请在 tools/archlint/plugin_layers.go 的 pluginLayers 表中使用 framework 或 business"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("无效分层 %v 应报出插件名称及允许的分类，实际为 %v", layer, err)
		}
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

func TestSDKCannotImportKernel(t *testing.T) {
	dir, cleanup, err := analysistest.WriteFiles(map[string]string{
		modulePath + "/internal/datadir/datadir.go": "package datadir\n",
		modulePath + "/sdk/kernel/kernel.go":        "package kernel\n",
		modulePath + "/sdk/tracecontext/request.go": "package tracecontext\n",
		modulePath + "/sdk/egresshttp/transport.go": "package egresshttp\n",
		modulePath + "/sdk/devweb/vite_dev.go":      "package devweb\n",
		modulePath + "/sdk/sdk.go": `package sdk

import (
	_ "github.com/Mr-zj388/qisheng/internal/datadir" // want "平台模块不得导入应用模块的包：github[.]com/Mr-zj388/qisheng/sdk 导入了 github[.]com/Mr-zj388/qisheng/internal/datadir"
	_ "github.com/Mr-zj388/qisheng/sdk/kernel"       // want "除 sdk/plugintest 外，SDK 不得导入内核包：github[.]com/Mr-zj388/qisheng/sdk 导入了 github[.]com/Mr-zj388/qisheng/sdk/kernel"
)
`,
		modulePath + "/sdk/httpx/httpx.go": `package httpx

import _ "github.com/Mr-zj388/qisheng/sdk/kernel" // want "除 sdk/plugintest 外，SDK 不得导入内核包：github[.]com/Mr-zj388/qisheng/sdk/httpx 导入了 github[.]com/Mr-zj388/qisheng/sdk/kernel"
`,
		modulePath + "/sdk/plugintest/plugintest.go": `package plugintest

import _ "github.com/Mr-zj388/qisheng/sdk/kernel"
`,
		modulePath + "/plugins/llmapi/llmapi.go": `package llmapi

import (
	_ "github.com/Mr-zj388/qisheng/sdk/devweb"       // want "业务层插件不得导入平台底层辅助包：github[.]com/Mr-zj388/qisheng/plugins/llmapi 导入了 github[.]com/Mr-zj388/qisheng/sdk/devweb"
	_ "github.com/Mr-zj388/qisheng/sdk/egresshttp"   // want "业务层插件不得导入平台底层辅助包：github[.]com/Mr-zj388/qisheng/plugins/llmapi 导入了 github[.]com/Mr-zj388/qisheng/sdk/egresshttp"
	_ "github.com/Mr-zj388/qisheng/sdk/tracecontext" // want "业务层插件不得导入平台底层辅助包：github[.]com/Mr-zj388/qisheng/plugins/llmapi 导入了 github[.]com/Mr-zj388/qisheng/sdk/tracecontext"
)
`,
		modulePath + "/plugins/server/server.go": `package server

import (
	_ "github.com/Mr-zj388/qisheng/sdk/devweb"
	_ "github.com/Mr-zj388/qisheng/sdk/tracecontext"
)
`,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	analysistest.Run(t, dir, analyzer, modulePath+"/sdk/...", modulePath+"/plugins/...")
}
