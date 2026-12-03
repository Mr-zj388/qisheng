//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

const interruptPID = "QISHENG_E2E_INTERRUPT_PID"

var kernel32 = syscall.NewLazyDLL("kernel32.dll")

func startConsole(cmd *exec.Cmd) error {
	if cmd.SysProcAttr != nil && cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW != 0 {
		return cmd.Start()
	}
	// 有些进程启动器会禁用 Ctrl+C，启动子进程前清除可继承的忽略标记。
	if result, _, err := kernel32.NewProc("SetConsoleCtrlHandler").Call(0, 0); result == 0 {
		return fmt.Errorf("启用控制台 Ctrl+C: %w", err)
	}
	// Ctrl+C 会发给整座控制台，单独创建控制台可隔离 Task 和测试进程。
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_CONSOLE
	cmd.SysProcAttr.HideWindow = true
	return cmd.Start()
}

func interruptConsole(ctx context.Context, process *os.Process) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSendConsoleInterrupt$")
	cmd.Env = append(cmd.Environ(), interruptPID+"="+strconv.Itoa(process.Pid))
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("发送控制台事件: %w\n%s", err, output)
	}
	return nil
}

func TestSendConsoleInterrupt(t *testing.T) {
	value := os.Getenv(interruptPID)
	if value == "" {
		return
	}
	pid, err := strconv.ParseUint(value, 10, 32)
	if err != nil || pid == 0 || pid == 0xffffffff {
		t.Fatalf("无效的控制台进程 ID %q", value)
	}
	if result, _, err := kernel32.NewProc("FreeConsole").Call(); result == 0 {
		t.Fatalf("脱离辅助进程原有的控制台失败：%v", err)
	}
	if result, _, err := kernel32.NewProc("AttachConsole").Call(uintptr(pid)); result == 0 {
		t.Fatalf("连接目标控制台失败：%v", err)
	}
	// 在连接后设置忽略 Ctrl+C，发送者才能等到调用结果。
	if result, _, err := kernel32.NewProc("SetConsoleCtrlHandler").Call(0, 1); result == 0 {
		t.Fatalf("设置辅助进程的控制台处理程序失败：%v", err)
	}
	if result, _, err := kernel32.NewProc("GenerateConsoleCtrlEvent").Call(syscall.CTRL_C_EVENT, 0); result == 0 {
		t.Fatalf("发送控制台 Ctrl+C 事件失败：%v", err)
	}
}
