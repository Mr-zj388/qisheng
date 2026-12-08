package kernel

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWritePluginStateReplacesExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), strings.Repeat("目录", 30), strings.Repeat("a", 100), strings.Repeat("b", 100), "plugins.json")
	if err := writePluginState(path, map[string]bool{"sample": false}); err != nil {
		t.Fatal(err)
	}
	if err := writePluginState(path, map[string]bool{"sample": true}); err != nil {
		t.Fatal(err)
	}
	assertPluginStateContents(t, path, "{\"sample\":true}\n")
}

func assertPluginStateContents(t *testing.T, path, want string) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil || string(contents) != want {
		t.Fatalf("状态文件内容为 %q，期望 %q，读取错误 %v", contents, want, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != "plugins.json" {
		t.Fatalf("状态目录应仅保留 plugins.json：%v，%v", entries, err)
	}
}
