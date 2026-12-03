//go:build e2e && !windows

package e2e

import (
	"context"
	"os"
	"os/exec"
)

func startConsole(cmd *exec.Cmd) error {
	return cmd.Start()
}

func interruptConsole(_ context.Context, process *os.Process) error {
	return process.Signal(os.Interrupt)
}
