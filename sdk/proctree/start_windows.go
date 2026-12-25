package proctree

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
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
		return nil, fmt.Errorf("创建子进程 Job: %w", err)
	}
	closeJob := func() error {
		if err := windows.CloseHandle(job); err != nil {
			return fmt.Errorf("关闭子进程 Job 句柄: %w", err)
		}
		return nil
	}
	started := false
	defer func() {
		if err != nil {
			err = errors.Join(err, closeJob())
			if started {
				// 先关闭 Job。即使 Kill 失败后已释放进程句柄，仍须由
				// Cmd.Wait 收尾标准流并关闭各管道父端。
				_ = cmd.Wait()
			}
		}
	}()
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	// 不启用任何 breakaway 标志，后代进程也随 Job 一起回收。
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return nil, fmt.Errorf("设置子进程 Job: %w", err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}
	if _, file := cmd.Stdin.(*os.File); !file && cmd.Stdin != nil {
		// Cmd.Start 会立即复制非文件输入。先让它等在空管道上，成功才读
		// 调用方的流，失败则用错误结束复制，避免 Wait 卡在未关闭的输入上。
		reader, writer := io.Pipe()
		cmd.Stdin = io.MultiReader(reader, cmd.Stdin)
		defer func() { _ = writer.CloseWithError(err) }()
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	started = true
	// 子进程执行前即受 Job 约束。若宿主恰在 CreateProcess 返回到绑定之间的
	// 微小窗口被强杀，仍可能留下未执行的挂起进程，并锁住可执行文件。
	// 由 #132 在 Go 1.28 切换为创建时入 Job。https://devblogs.microsoft.com/oldnewthing/20230209-00/?p=107812
	var bindErr error
	handleErr := cmd.Process.WithHandle(func(handle uintptr) {
		if err := assign(job, windows.Handle(handle)); err != nil {
			bindErr = fmt.Errorf("绑定子进程 Job: %w", err)
			return
		}
		if err := resume(windows.Handle(handle)); err != nil {
			bindErr = fmt.Errorf("恢复子进程: %w", err)
		}
	})
	if handleErr != nil {
		handleErr = fmt.Errorf("访问子进程句柄: %w", handleErr)
	}
	if err := errors.Join(handleErr, bindErr); err != nil {
		if killErr := cmd.Process.Kill(); killErr != nil {
			cleanupErr := errors.Join(killErr, cmd.Process.Release())
			return nil, errors.Join(err, fmt.Errorf("回收启动失败的子进程: %w", cleanupErr))
		}
		return nil, err
	}
	return func() (err error) {
		defer func() { err = errors.Join(err, closeJob()) }()
		if err := windows.TerminateJobObject(job, 1); err != nil {
			return fmt.Errorf("终止子进程 Job: %w", err)
		}
		// JOBOBJECT_BASIC_ACCOUNTING_INFORMATION 的 Windows 布局。
		var accounting struct {
			TotalUserTime             int64
			TotalKernelTime           int64
			ThisPeriodTotalUserTime   int64
			ThisPeriodTotalKernelTime int64
			TotalPageFaultCount       uint32
			TotalProcesses            uint32
			ActiveProcesses           uint32
			TotalTerminatedProcesses  uint32
		}
		// TerminateJobObject 返回后，孙进程（如 WebView2 浏览器进程树）可能还在退出。
		// 按短间隔轮询直到活动进程归零，避免慢速环境下误报超时。
		deadline := time.Now().Add(2 * time.Second)
		for {
			if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&accounting)), uint32(unsafe.Sizeof(accounting)), nil); err != nil {
				return fmt.Errorf("查询子进程 Job 活动进程数: %w", err)
			}
			if accounting.ActiveProcesses == 0 {
				return nil
			}
			if !time.Now().Before(deadline) {
				return fmt.Errorf("等待子进程 Job 清空超时，仍有 %d 个活动进程", accounting.ActiveProcesses)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}, nil
}
