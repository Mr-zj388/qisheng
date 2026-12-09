//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"go.yaml.in/yaml/v4"
)

func TestConsoleConfigSchema(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, *consolePath, "config-schema").Output()
	if err != nil {
		t.Fatal(err)
	}
	schemaPath := filepath.Join("..", "config.schema.json")
	checkedIn, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, bytes.ReplaceAll(checkedIn, []byte("\r\n"), []byte("\n"))) {
		t.Error("生成结果与仓库产物不同，请运行 task gen")
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join("..", "profiles", "headless.yaml"), filepath.Join("..", "profiles", "desktop.yaml"), filepath.Join("..", "config.example.yaml")} {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		header, _, _ := strings.Cut(string(content), "\n")
		ref, ok := strings.CutPrefix(strings.TrimSpace(header), "# yaml-language-server: $schema=")
		if !ok || filepath.Join(filepath.Dir(path), ref) != schemaPath {
			t.Errorf("%s 的首行应引用生成的配置结构，实际为 %q", path, header)
		}
		var value any
		if err := yaml.Load(content, &value); err != nil {
			t.Fatal(err)
		}
		if err := resolved.Validate(value); err != nil {
			t.Errorf("%s 应符合生成的配置结构：%v", path, err)
		}
	}
	for _, tc := range []struct {
		yaml  string
		valid bool
	}{
		{"plugins: {server: {readHeaderTimeoutMs: 200}}", true},
		{"plugins: {server: {readHeaderTimeoutMs: 0}}", false},
		{"plugins: {server: {readHeaderTimeoutMs: 2147483648}}", false},
		{"plugins: {server: {critical: false}}", false},
		{"plugins: {shell: {homeRoute: /system/plugins}}", true},
		{"plugins: {shell: {homeRoute: 42}}", false},
		{"plugins: {conversations: {runTimeoutMs: 2000}}", true},
		{"plugins: {conversations: {runTimeoutMs: 0}}", false},
		{"plugins: {conversations: {runTimeoutMs: 2147483648}}", false},
		{`plugins: {shell: {homeRoute: ""}}`, false},
		{"plugins: [{id: desktop, stopOnRuntimeFailure: true}]", true},
		{"plugins: [{id: desktop, stopOnRuntimeFailure: wrong}]", false},
		{"plugins: {desktop: {stopOnRuntimeFailure: true}}", false},
		{"plugins: [{id: server, config: {readHeaderTimeoutMs: wrong}}]", false},
		{"plugins: [{id: models, mode: out_of_process, enabled: false}]", true},
		{"plugins: [{id: models, mode: null}]", false},
		{"plugins: [{id: models, config: {mode: in_process}}]", false},
		{"plugins: [{id: storage, config: {dataDir: /another-data-dir}}]", false},
		{"plugins: [{id: desktop, mode: out_of_process}]", false},
		{"plugins: {storage: {mode: out_of_process}, server: {mode: in_process}}", true},
		{"plugins: {storage: {dataDir: /another-data-dir}}", false},
		{"plugins: {models: {mode: subprocess}}", false},
		{"plugins: {server: {mode: out_of_process}}", false},
		{"plugins: [{id: unknown}]", false},
	} {
		var value any
		if err := yaml.Load([]byte(tc.yaml), &value); err != nil {
			t.Fatal(err)
		}
		if err := resolved.Validate(value); (err == nil) != tc.valid {
			t.Errorf("配置 %q 的预期有效性为 %t，实际校验错误 %v", tc.yaml, tc.valid, err)
		}
	}
}
