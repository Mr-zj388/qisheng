package kernel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
)

func TestProcessPluginFailedStartRemovesSocketDir(t *testing.T) {
	tmp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, tmp)
	}
	const existingDir = "plugin-dir-existing"
	if err := os.Mkdir(filepath.Join(tmp, existingDir), 0o700); err != nil {
		t.Fatal(err)
	}
	runtime := &processRuntime{
		command: ProcessCommand{Path: filepath.Join(tmp, "missing-plugin.exe")}, timeout: 5 * time.Second,
		releaseHost: func() {}, host: &pluginHost{logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
	}
	if err := runtime.start(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("期望插件命令不存在，实际 %v", err)
	}
	if err := runtime.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != existingDir {
		t.Fatalf("应只保留原有目录 %q，实际目录内容 %v", existingDir, entries)
	}
}

// StartWithChildProcessStateForTest 暴露单插件关停时的 OS 退出状态，仅用于集成测试。
func StartWithChildProcessStateForTest(ctx context.Context, logger *slog.Logger, plugin sdk.Plugin, options Options) (func() (*os.ProcessState, error), error) {
	k, err := launch(ctx, logger, []sdk.Plugin{plugin}, options)
	if err != nil {
		return nil, err
	}
	if err := <-k.started; err != nil {
		<-k.closed
		return nil, k.err
	}
	runtime := k.plugins[0].attempt.runtime.(*processRuntime)
	return func() (*os.ProcessState, error) {
		k.cancel(context.Canceled)
		<-k.closed
		select {
		case <-runtime.process.exited:
			return runtime.process.cmd.ProcessState, k.err
		default:
			return nil, k.err
		}
	}, nil
}
