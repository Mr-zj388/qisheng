//go:build windows

package v2proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin/runner"
	"golang.org/x/sys/windows"
)

var (
	ntdll           = windows.NewLazySystemDLL("ntdll.dll")
	ntResumeProcess = ntdll.NewProc("NtResumeProcess")
)

const (
	// PROCESS_SUSPEND_RESUME 允许调用 NtResumeProcess 恢复挂起进程
	processSuspendResume = 0x0800
)

// JobRunner 实现 go-plugin v1.8.0 的 runner.Runner 接口：
// 以 CREATE_NO_WINDOW | CREATE_SUSPENDED 启动子进程 -> 绑定独立 Job Object（仅 KILL_ON_JOB_CLOSE）-> NtResumeProcess 恢复执行。
type JobRunner struct {
	logger hclog.Logger
	cmd    *exec.Cmd
	stdout io.ReadCloser
	stderr io.ReadCloser

	mu   sync.Mutex
	job  windows.Handle
	pid  int
	path string
}

var _ runner.Runner = (*JobRunner)(nil)

func NewJobRunner(logger hclog.Logger, binPath string, args []string, extraEnv []string, specCmd *exec.Cmd) (*JobRunner, error) {
	cmd := exec.Command(binPath, args...)
	// 继承 go-plugin 填充的环境变量（AutoMTLS、MagicCookie、PLUGIN_MULTIPLEX_GRPC 等）
	if specCmd != nil && len(specCmd.Env) > 0 {
		cmd.Env = append([]string(nil), specCmd.Env...)
	} else {
		cmd.Env = os.Environ()
	}
	cmd.Env = append(cmd.Env, extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED,
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("StdoutPipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("StderrPipe: %w", err)
	}

	return &JobRunner{
		logger: logger,
		cmd:    cmd,
		stdout: stdout,
		stderr: stderr,
		path:   binPath,
	}, nil
}

func createKillOnCloseJobOnly() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("CreateJobObject: %w", err)
	}
	// 仅设置 JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE，不含 BREAKAWAY_OK
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		return 0, fmt.Errorf("SetInformationJobObject: %w", err)
	}
	return job, nil
}

func (r *JobRunner) Start(_ context.Context) error {
	job, err := createKillOnCloseJobOnly()
	if err != nil {
		return err
	}

	if err := r.cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return fmt.Errorf("cmd.Start (CREATE_SUSPENDED): %w", err)
	}

	pid := r.cmd.Process.Pid
	cleanupOnErr := func() {
		_ = windows.TerminateJobObject(job, 1)
		_ = r.cmd.Process.Kill()
		_ = windows.CloseHandle(job)
	}

	access := uint32(windows.PROCESS_SET_QUOTA | windows.PROCESS_TERMINATE | processSuspendResume)
	procHandle, err := windows.OpenProcess(access, false, uint32(pid))
	if err != nil {
		cleanupOnErr()
		return fmt.Errorf("OpenProcess(%d): %w", pid, err)
	}
	defer windows.CloseHandle(procHandle)

	if err := windows.AssignProcessToJobObject(job, procHandle); err != nil {
		cleanupOnErr()
		return fmt.Errorf("AssignProcessToJobObject(%d): %w", pid, err)
	}

	statusCode, _, _ := ntResumeProcess.Call(uintptr(procHandle))
	if statusCode != 0 {
		cleanupOnErr()
		return fmt.Errorf("NtResumeProcess(%d) failed with NTSTATUS=0x%08x", pid, statusCode)
	}

	r.mu.Lock()
	r.job = job
	r.pid = pid
	r.mu.Unlock()
	return nil
}

// TerminateJob 显式强杀该插件的独立 Job Object（含所有子孙进程）。
func (r *JobRunner) TerminateJob() error {
	r.mu.Lock()
	job := r.job
	r.job = 0
	r.mu.Unlock()
	if job == 0 {
		return nil
	}
	err := windows.TerminateJobObject(job, 1)
	_ = windows.CloseHandle(job)
	return err
}

func (r *JobRunner) Wait(_ context.Context) error {
	err := r.cmd.Wait()
	return err
}

func (r *JobRunner) Kill(_ context.Context) error {
	_ = r.TerminateJob()
	if r.cmd.Process != nil {
		err := r.cmd.Process.Kill()
		if !errors.Is(err, os.ErrProcessDone) {
			return err
		}
	}
	return nil
}

func (r *JobRunner) Stdout() io.ReadCloser { return r.stdout }
func (r *JobRunner) Stderr() io.ReadCloser { return r.stderr }
func (r *JobRunner) Name() string          { return r.path }

func (r *JobRunner) ID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return fmt.Sprintf("%d", r.pid)
}

func (r *JobRunner) Diagnose(_ context.Context) string {
	return fmt.Sprintf("JobRunner(%s, pid=%s)", r.path, r.ID())
}

func (r *JobRunner) PluginToHost(pluginNet, pluginAddr string) (string, string, error) {
	return pluginNet, pluginAddr, nil
}

func (r *JobRunner) HostToPlugin(hostNet, hostAddr string) (string, string, error) {
	return hostNet, hostAddr, nil
}
