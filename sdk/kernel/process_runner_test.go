package kernel

import (
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/internal/childrace"
)

func TestProcessRunnerDrainsOutputAfterExit(t *testing.T) {
	const output = "插件启动输出\n最后一行 stdout\n"
	stderr := strings.Repeat("插件崩溃日志\n", 64) + "最后一行 stderr"
	if args := flag.Args(); len(args) == 1 && args[0] == "qisheng-test-runner-output" {
		_, _ = io.WriteString(os.Stdout, output)
		_, _ = io.WriteString(os.Stderr, stderr)
		os.Exit(7)
	}
	runner, ctx := startProcessOutputTest(t)
	for name, stream := range map[string]struct {
		reader io.Reader
		want   string
	}{"stdout": {runner.stdout, output}, "stderr": {runner.stderr, stderr}} {
		got, err := io.ReadAll(stream.reader)
		if err != nil || string(got) != stream.want {
			t.Errorf("%s 应完整读至 EOF，得到 %d/%d 字节，错误 %v", name, len(got), len(stream.want), err)
		}
	}
	var exitErr *exec.ExitError
	if err := runner.Wait(ctx); !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("期望插件以状态码 7 退出，实际 %v", err)
	}
}

func TestProcessRunnerClosesUndrainedOutputAtDeadline(t *testing.T) {
	runner, _ := startProcessOutputTest(t)
	// 模拟 go-plugin 的读协程未排空，因此也无法调用 Runner.Wait。
	time.Sleep(3 * nativeOutputDrainTimeout)
	for _, stream := range []*os.File{runner.stdout, runner.stderr} {
		if n, err := stream.Read(make([]byte, 1)); n != 0 || !errors.Is(err, os.ErrClosed) {
			t.Errorf("等待排空超时后的 %s 应关闭，实际读到 %d 字节，错误 %v", stream.Name(), n, err)
		}
	}
}

func startProcessOutputTest(t *testing.T) (*processRunner, context.Context) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	runner := &processRunner{
		cmd:        exec.Command(exe, "-test.run=^TestProcessRunnerDrainsOutputAfterExit$", "--", "qisheng-test-runner-output"),
		processCtx: ctx,
	}
	runner.cmd.Env = append(runner.cmd.Environ(), childrace.Env(t)...)
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runner.closeOutput)
	// 读端故意等到进程树退出后再读取。go-plugin 也在排空两条管道后才调用 Wait。
	select {
	case <-runner.exited:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return runner, ctx
}
