package protocheck

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestProtoBreaking(t *testing.T) {
	t.Setenv("GOWORK", "off")
	config, err := os.ReadFile(filepath.Join("..", "..", "buf.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	const original = "string note = 2;"
	const changedType = "bytes note = 2;"
	const deleted = "reserved 2; reserved \"note\";"
	baseline := writeWorkspace(t, config, original, original)
	tests := []struct {
		name        string
		publicField string
		testField   string
		rule        string
	}{
		{"公开契约新增可选字段", original + "\n  optional string label = 3;", original, ""},
		{"公开契约删除字段", deleted, original, "FIELD_NO_DELETE"},
		{"公开契约修改字段类型", changedType, original, "FIELD_SAME_TYPE"},
		{"测试契约删除字段", original, deleted, ""},
		{"测试契约修改字段类型", original, changedType, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			current := writeWorkspace(t, config, test.publicField, test.testField)
			cmd := exec.CommandContext(t.Context(), "go", "tool", "buf", "breaking", current, "--against", baseline, "--error-format=json")
			cmd.Dir = ".."
			output, err := cmd.CombinedOutput()
			if test.rule == "" {
				if err != nil {
					t.Fatalf("buf breaking 应通过，实际返回 %v\n%s", err, output)
				}
				return
			}
			if cmd.ProcessState.ExitCode() != 100 || !bytes.Contains(output, []byte(test.rule)) {
				t.Fatalf("buf breaking 应报告 %s 和退出码 100，实际返回 %v\n%s", test.rule, err, output)
			}
		})
	}
}

func writeWorkspace(t *testing.T, config []byte, publicField, testField string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "buf.yaml"), config, 0o644); err != nil {
		t.Fatal(err)
	}
	protos := []struct{ dir, pkg, field string }{
		{"proto/sample/v1", "sample.v1", publicField},
		{"proto/testplugin/v1", "testplugin.v1", testField},
	}
	for _, proto := range protos {
		dir := filepath.Join(root, proto.dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		schema := "syntax = \"proto3\";\n\npackage " + proto.pkg +
			";\n\nmessage Sample {\n  string id = 1;\n  " + proto.field + "\n}\n"
		if err := os.WriteFile(filepath.Join(dir, "sample.proto"), []byte(schema), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
