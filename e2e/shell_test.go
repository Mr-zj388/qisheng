//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReleaseDoesNotExposeSettingsProbes(t *testing.T) {
	t.Setenv("QISHENG_E2E_SETTINGS", "1")
	testConsoleServe(t, *consolePath, false, func(ctx context.Context, client *http.Client, url string) {
		status, body, err := request(ctx, client, http.MethodGet, url+"/settings")
		if err != nil || status != http.StatusOK {
			t.Fatalf("正式构建无法打开设置页：HTTP %d，%v", status, err)
		}
		for _, marker := range []string{"settingsa", "settingsz", "测试常规设置"} {
			if strings.Contains(string(body), marker) {
				t.Errorf("正式构建的设置页包含测试插件内容 %q", marker)
			}
		}
	})
}

func TestConsoleWithoutFrontend(t *testing.T) {
	// 模拟删除全部 Vite 产物，保留仓库中的提示页，也不改动实际构建目录。
	overlay := struct{ Replace map[string]string }{Replace: make(map[string]string)}
	for _, plugin := range []string{"shell", "system"} {
		dist, err := filepath.Abs(filepath.Join("../plugins", plugin, "site", "dist"))
		if err != nil {
			t.Fatal(err)
		}
		err = filepath.WalkDir(dist, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				overlay.Replace[path] = ""
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	overlayJSON, err := json.Marshal(overlay)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	overlayFile := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayFile, overlayJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "qisheng-unbuilt.exe")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-overlay", overlayFile, "-o", binary, "./cmd/qisheng")
	cmd.Dir = ".."
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("未构建前端时 go build 失败：%v\n%s", err, output)
	}

	testConsoleServe(t, binary, false, func(ctx context.Context, client *http.Client, url string) {
		status, body, err := request(ctx, client, http.MethodGet, url+"/")
		if err != nil || status != http.StatusOK || !strings.Contains(string(body), "前端未构建") {
			t.Fatalf("未构建前端时应显示提示，得到 HTTP %d，%s，错误 %v", status, body, err)
		}
	})
}
