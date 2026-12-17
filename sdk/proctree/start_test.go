package proctree_test

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/internal/childrace"
	"github.com/Mr-zj388/qisheng/sdk/proctree"
)

func TestStartStopsProcessTree(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const run = "-test.run=^TestStartStopsProcessTree$"
	switch flag.Arg(0) {
	case "grandchild":
		fmt.Println("ready")
		time.Sleep(20 * time.Second)
		return
	case "child":
		if input, err := io.ReadAll(os.Stdin); err != nil || string(input) != "启动" {
			t.Fatalf("未收到标准输入，内容 %q，错误 %v", input, err)
		}
		grandchild := exec.Command(exe, run, "--", "grandchild")
		grandchild.Stdout = os.Stdout
		if err := grandchild.Run(); err != nil {
			t.Fatal(err)
		}
		return
	}

	cmd := exec.Command(exe, run, "--", "child")
	cmd.Env = append(cmd.Environ(), childrace.Env(t)...)
	cmd.Stdin = strings.NewReader("启动")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stop, err := proctree.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
		var exitErr *exec.ExitError
		if err := cmd.Wait(); !errors.As(err, &exitErr) {
			t.Errorf("子进程未被终止: %v", err)
		}
	})
	timeout := time.AfterFunc(5*time.Second, func() { _ = stdout.Close() })
	defer timeout.Stop()
	reader := bufio.NewReader(stdout)
	if line, err := reader.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("孙进程未就绪: %q，错误 %v", line, err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	// 在 Wait 关闭读端之前检查 EOF，子进程和孙进程都退出才会释放全部写端。
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("停止后进程树仍持有输出管道: %v", err)
	}
}
