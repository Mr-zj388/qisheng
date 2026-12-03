package applog_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/applog"
)

func TestDailyLogRotationAndRetention(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "logs")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"qisheng-2026-11-17.log", "qisheng-2026-11-18.log", "qisheng-2026-11-19.log", "qisheng-notes.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 1, 23, 59, 0, 0, time.Local)
	var stderr bytes.Buffer
	logger, closer, err := applog.Open(dataDir, &stderr, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := closer.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := os.Stat(filepath.Join(dir, "qisheng-2026-11-17.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("启动时应清理过期日志：%v", err)
	}
	logger = logger.With("plugin_id", "server")
	logger.Info("第一天的日志")
	logger.Warn("第一天的告警")
	now = now.Add(2 * time.Minute)
	logger.Info("第二天的日志")

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	want := []string{"qisheng-2026-11-19.log", "qisheng-2026-12-01.log", "qisheng-2026-12-02.log", "qisheng-notes.log"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("轮换后日志文件为 %v，期望 %v", names, want)
	}
	for name, messages := range map[string][]string{
		"qisheng-2026-12-01.log": {"第一天的日志", "第一天的告警"},
		"qisheng-2026-12-02.log": {"第二天的日志"},
	} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		scanner := bufio.NewScanner(bytes.NewReader(data))
		for scanner.Scan() {
			var line struct {
				Message string `json:"msg"`
				Plugin  string `json:"plugin_id"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &line); err != nil || line.Plugin != "server" {
				t.Fatalf("%s 中的 JSON 日志行不符：%s，错误 %v", name, scanner.Bytes(), err)
			}
			got = append(got, line.Message)
		}
		if err := scanner.Err(); err != nil || !reflect.DeepEqual(got, messages) {
			t.Errorf("%s 的日志为 %v，期望 %v，错误 %v", name, got, messages, err)
		}
	}
	for _, line := range []string{"level=INFO msg=第一天的日志 plugin_id=server", "level=WARN msg=第一天的告警 plugin_id=server", "level=INFO msg=第二天的日志 plugin_id=server"} {
		if !strings.Contains(stderr.String(), line) {
			t.Errorf("控制台缺少日志 %q：%s", line, &stderr)
		}
	}
}
