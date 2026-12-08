package kernel

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var ntResumeProcess = windows.NewLazySystemDLL("ntdll.dll").NewProc("NtResumeProcess")

func startProcessTree(cmd *exec.Cmd) (func() error, error) {
	if err := ntResumeProcess.Find(); err != nil {
		return nil, err
	}
	return startWindowsProcessTree(cmd, windows.AssignProcessToJobObject, func(process windows.Handle) error {
		if status, _, _ := ntResumeProcess.Call(uintptr(process)); int32(status) < 0 {
			return fmt.Errorf("NtResumeProcess NTSTATUS %#x", uint32(status))
		}
		return nil
	})
}

func startWindowsProcessTree(cmd *exec.Cmd, assign func(job, process windows.Handle) error, resume func(windows.Handle) error) (_ func() error, err error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("创建插件 Job: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, windows.CloseHandle(job))
		}
	}()
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, fmt.Errorf("设置插件 Job: %w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	// 子进程执行前即受 Job 约束。若宿主恰在 CreateProcess 返回到绑定之间的
	// 微小窗口被强杀，仍可能留下未执行的挂起进程。待 Go 提供创建时入 Job 的
	// 属性后可在这里消除该窗口。https://devblogs.microsoft.com/oldnewthing/20230209-00/?p=107812
	var bindErr error
	handleErr := cmd.Process.WithHandle(func(handle uintptr) {
		if err := assign(job, windows.Handle(handle)); err != nil {
			bindErr = fmt.Errorf("绑定插件 Job: %w", err)
			return
		}
		if err := resume(windows.Handle(handle)); err != nil {
			bindErr = fmt.Errorf("恢复插件进程: %w", err)
		}
	})
	if err := errors.Join(handleErr, bindErr); err != nil {
		if killErr := cmd.Process.Kill(); killErr != nil {
			return nil, errors.Join(err, killErr, cmd.Process.Release())
		}
		_ = cmd.Wait()
		return nil, err
	}
	return func() error {
		return errors.Join(windows.TerminateJobObject(job, 1), windows.CloseHandle(job))
	}, nil
}
