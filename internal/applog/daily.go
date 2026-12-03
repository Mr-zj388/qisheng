package applog

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	retentionDays = 14
	logPrefix     = "qisheng-"
	logSuffix     = ".log"
)

// Open 打开当天的日志文件。提供 stderr 时同时输出控制台文本日志。
func Open(dataDir string, stderr io.Writer, now func() time.Time) (*slog.Logger, io.Closer, error) {
	dir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("创建日志目录 %q: %w", dir, err)
	}
	writer := &dailyWriter{dir: dir, now: now}
	var handler slog.Handler = slog.NewJSONHandler(writer, nil)
	if stderr != nil {
		textHandler := slog.NewTextHandler(stderr, nil)
		writer.console = slog.New(textHandler)
		handler = slog.NewMultiHandler(handler, textHandler)
	}
	if err := writer.rotate(now()); err != nil {
		return nil, nil, err
	}
	return slog.New(handler), writer, nil
}

type dailyWriter struct {
	mu      sync.Mutex
	dir     string
	now     func() time.Time
	day     string
	file    *os.File
	console *slog.Logger
	closed  bool
}

func (w *dailyWriter) Write(data []byte) (n int, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	// slog 的便捷方法不返回 Handler 错误，在控制台单独报告写盘失败。
	defer func() {
		if err != nil && w.console != nil {
			w.console.Error("写入日志文件失败", "error", err)
		}
	}()
	now := w.now()
	if w.file == nil || now.Format(time.DateOnly) != w.day {
		if err := w.rotate(now); err != nil {
			return 0, err
		}
	}
	return w.file.Write(data)
}

func (w *dailyWriter) rotate(now time.Time) error {
	if w.file != nil {
		err := w.file.Close()
		w.file = nil
		if err != nil {
			return fmt.Errorf("关闭前一日的日志文件: %w", err)
		}
	}
	day := now.Format(time.DateOnly)
	path := filepath.Join(w.dir, logPrefix+day+logSuffix)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("打开日志文件 %q: %w", path, err)
	}
	w.file, w.day = file, day

	if err := w.prune(now); err != nil {
		const message = "清理过期日志失败"
		// 直接写入已打开的文件，避免清理告警重新进入 dailyWriter。
		slog.New(slog.NewJSONHandler(file, nil)).Warn(message, "error", err)
		if w.console != nil {
			w.console.Warn(message, "error", err)
		}
	}
	return nil
}

func (w *dailyWriter) prune(now time.Time) error {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return fmt.Errorf("列出日志文件: %w", err)
	}
	oldest := now.AddDate(0, 0, 1-retentionDays).Format(time.DateOnly)
	var cleanupErr error
	for _, entry := range entries {
		date, prefixed := strings.CutPrefix(entry.Name(), logPrefix)
		date, suffixed := strings.CutSuffix(date, logSuffix)
		if entry.Type().IsRegular() && prefixed && suffixed && date < oldest {
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				continue
			}
			if err := os.Remove(filepath.Join(w.dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, fmt.Errorf("删除归档 %q: %w", entry.Name(), err))
			}
		}
	}
	return cleanupErr
}

func (w *dailyWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	if w.file == nil {
		return nil
	}
	if err := w.file.Close(); err != nil {
		return fmt.Errorf("关闭日志文件: %w", err)
	}
	w.file = nil
	return nil
}
