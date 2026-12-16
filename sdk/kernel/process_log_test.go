package kernel

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestProcessOutputExactFragments(t *testing.T) {
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			var logs bytes.Buffer
			output := newProcessOutput(slog.New(slog.NewJSONHandler(&logs, nil)))
			writer := output.stdout
			if stream == "stderr" {
				writer = output.stderr
			}
			chunk := strings.Repeat("x", 16<<10)
			if _, err := writer.Write([]byte(chunk + "\n" + chunk + chunk)); err != nil {
				t.Fatal(err)
			}
			writer.finish()
			if got := bytes.Count(logs.Bytes(), []byte("\n")); got != 3 {
				t.Fatalf("16 KiB 换行和 32 KiB 无换行应输出 3 条日志，实际 %d 条", got)
			}
		})
	}
}

func TestProcessOutputDrainTimeout(t *testing.T) {
	const prefix = `{"@level":"DEBUG","@message":"`
	for _, tc := range []struct{ name, pending, want string }{
		{"未换行", "最后一行", "之前 最后一行"},
		{"候选跨片", prefix + strings.Repeat("x", (16<<10)-len(prefix)-1) + "崩溃", "x崩溃"},
		{"完整调试记录", prefix + strings.Repeat("x", 20<<10) + `"}`, "之前"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				output := newProcessOutput(slog.New(slog.DiscardHandler))
				if _, err := output.nativeStderr.Write([]byte("之前\n" + tc.pending)); err != nil {
					t.Fatal(err)
				}
				// 模拟孙进程仍持有管道，读端迟迟没有收到 EOF。
				cause := errors.New("进程退出")
				got := output.withCrashTail(cause).Error()
				if !strings.HasSuffix(got, tc.want) {
					t.Fatalf("超时后诊断应以 %q 结尾，实际尾部 %q", tc.want, got[max(0, len(got)-60):])
				}
				output.nativeStderr.finish()
				close(output.nativeReadDone)
				if final := output.withCrashTail(cause).Error(); final != got {
					t.Error("排空前后的诊断不一致")
				}
			})
		})
	}
}

func TestProcessOutputDrainTimeoutDuringLogWrite(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }()
	output := newProcessOutput(slog.New(slog.NewTextHandler(writer, nil)))
	go func() {
		_, _ = output.nativeStderr.Write([]byte("崩溃原因\n"))
		_ = writer.Close()
	}()
	// 只接收首字节，确保日志器仍阻塞在写入中，持有原生 stderr 的锁。
	if _, err := reader.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- output.withCrashTail(errors.New("进程退出")) }()
	select {
	case got := <-done:
		if !strings.HasSuffix(got.Error(), "崩溃原因") {
			t.Fatalf("缺少已收集的 stderr：%v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("排空超时后崩溃诊断仍在等待日志写入")
	}
}
