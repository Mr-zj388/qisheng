package applog_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/applog"
	"golang.org/x/sys/windows"
)

func TestDailyLogContinuesWhenArchiveIsInUse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		atStartup bool
	}{
		{name: "启动", atStartup: true},
		{name: "换日"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			dir := filepath.Join(dataDir, "logs")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			archive := filepath.Join(dir, "qisheng-2026-11-18.log")
			release := holdArchiveWithoutDeleteSharing(t, archive)

			newDay := time.Date(2026, 12, 2, 0, 1, 0, 0, time.Local)
			now := newDay
			if !tc.atStartup {
				now = now.Add(-2 * time.Minute)
			}
			var stderr bytes.Buffer
			logger, closer, err := applog.Open(dataDir, &stderr, func() time.Time { return now })
			if err != nil {
				t.Fatalf("过期归档被占用时应仍可打开日志：%v", err)
			}
			t.Cleanup(func() {
				if err := closer.Close(); err != nil {
					t.Error(err)
				}
			})

			now = newDay
			logger.Info("当天第一条日志")
			logger.Info("当天第二条日志")
			data, err := os.ReadFile(filepath.Join(dir, "qisheng-2026-12-02.log"))
			if err != nil {
				t.Fatalf("过期归档被占用时应仍能写入当天日志：%v", err)
			}
			for _, msg := range []string{"当天第一条日志", "当天第二条日志"} {
				if !bytes.Contains(data, []byte(`"msg":"`+msg+`"`)) {
					t.Errorf("当天文件缺少日志 %q：%s", msg, data)
				}
			}
			const warning = "清理过期日志失败"
			if bytes.Count(data, []byte(`"msg":"`+warning+`"`)) != 1 || strings.Count(stderr.String(), warning) != 1 {
				t.Errorf("同一轮清理应各输出一条文件和控制台告警。文件 %s，控制台 %s", data, &stderr)
			}
			if _, err := os.Stat(archive); err != nil {
				t.Fatalf("被占用的归档应保留到下一轮清理：%v", err)
			}

			release()
			now = newDay.AddDate(0, 0, 1)
			logger.Info("次日首次写入")
			if _, err := os.Stat(archive); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("下一次清理应重新删除已释放的归档：%v", err)
			}
		})
	}
}

func holdArchiveWithoutDeleteSharing(t *testing.T, path string) func() {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	file, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		if err := windows.CloseHandle(file); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(release)
	return release
}
