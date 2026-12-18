//go:build !windows

package proctree

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
)

func startProcessTree(cmd *exec.Cmd) (func() error, error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("终止子进程组: %w", err)
		}
		return nil
	}, nil
}
