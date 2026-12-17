package proctree

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsProcessTreeReleasesHandlesOnStartupFailure(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		assignFails    bool
		exitBeforeKill bool
	}{
		{name: "绑定失败", assignFails: true},
		{name: "恢复失败"},
		{name: "恢复失败且 Kill 被拒绝", exitBeforeKill: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(exe, "-test.run=^$")
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			stderr, err := cmd.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			pipes := map[string]io.Closer{"stdout": stdout, "stderr": stderr}
			if tc.exitBeforeKill {
				stdin, err := cmd.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				pipes["stdin"] = stdin
			} else {
				// 调用方尚未写入或关闭输入。超时才解除阻塞，防止回归时卡住整套测试。
				reader, writer := io.Pipe()
				cmd.Stdin = reader
				unblock := time.AfterFunc(2*time.Second, func() { _ = writer.Close() })
				defer func() {
					if !unblock.Stop() {
						t.Error("启动失败等待了调用方关闭 stdin")
					}
					_ = writer.Close()
					_ = reader.Close()
				}()
			}
			injected := errors.New(tc.name)
			var job, process, observer windows.Handle
			t.Cleanup(func() {
				if observer != 0 {
					_ = windows.TerminateProcess(observer, 1)
					_, _ = windows.WaitForSingleObject(observer, 5000)
					_ = windows.CloseHandle(observer)
				}
			})
			stop, err := startWindowsProcessTree(cmd, func(jobHandle, processHandle windows.Handle) error {
				job, process = jobHandle, processHandle
				self := windows.CurrentProcess()
				if err := windows.DuplicateHandle(self, process, self, &observer, windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, 0); err != nil {
					return err
				}
				if tc.assignFails {
					return injected
				}
				return windows.AssignProcessToJobObject(job, process)
			}, func(process windows.Handle) error {
				if tc.assignFails {
					t.Error("绑定失败后仍尝试恢复进程")
				}
				if tc.exitBeforeKill {
					// 模拟子进程在恢复失败后、回收开始前已经退出，触发 Windows 的 ERROR_ACCESS_DENIED。
					if err := windows.TerminateProcess(process, 1); err != nil {
						return err
					}
					if result, err := windows.WaitForSingleObject(process, 5000); err != nil || result != windows.WAIT_OBJECT_0 {
						return fmt.Errorf("等待测试进程提前退出，状态 %d，错误 %v", result, err)
					}
				}
				return injected
			})
			if stop != nil {
				_ = stop()
				t.Fatal("启动失败仍返回了停止函数")
			}
			if !errors.Is(err, injected) || errors.Is(err, windows.ERROR_ACCESS_DENIED) != tc.exitBeforeKill {
				t.Fatalf("未保留预期的启动与回收错误: %v", err)
			}
			for name, pipe := range pipes {
				if err := pipe.Close(); !errors.Is(err, os.ErrClosed) {
					t.Errorf("启动失败返回后 %s 管道父端仍未关闭: %v", name, err)
				}
			}
			if result, err := windows.WaitForSingleObject(observer, 0); err != nil || result != windows.WAIT_OBJECT_0 {
				t.Errorf("启动失败返回时进程仍未退出，状态 %d，错误 %v", result, err)
			}
			if (cmd.ProcessState == nil) != tc.exitBeforeKill {
				t.Errorf("只有 Kill 成功时才应回收退出状态，实际 %v", cmd.ProcessState)
			}
			var exitCode uint32
			if err := windows.GetExitCodeProcess(process, &exitCode); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
				t.Errorf("进程句柄未同步关闭: %v", err)
			}
			var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
			if err := windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
				t.Errorf("Job 句柄未同步关闭: %v", err)
			}
		})
	}
}
