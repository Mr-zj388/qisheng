package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
)

type processRunner struct {
	cmd            *exec.Cmd
	stdout, stderr *os.File
	exited         chan struct{}
	waitErr        error
}

func (r *processRunner) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stdout, out, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("创建插件 stdout 管道: %w", err)
	}
	defer func() { _ = out.Close() }()
	stderr, errOut, err := os.Pipe()
	if err != nil {
		_ = stdout.Close()
		return fmt.Errorf("创建插件 stderr 管道: %w", err)
	}
	defer func() { _ = errOut.Close() }()
	r.stdout, r.stderr = stdout, stderr
	r.cmd.Stdout, r.cmd.Stderr = out, errOut
	if err := r.cmd.Start(); err != nil {
		r.closeOutput()
		return err
	}
	// 直接交给命令的是文件描述符。Wait 只等直系进程，并不读取输出管道。
	r.exited = make(chan struct{})
	go func() {
		r.waitErr = r.cmd.Wait()
		close(r.exited)
	}()
	return nil
}

func (r *processRunner) Wait(ctx context.Context) error {
	select {
	case <-r.exited:
		r.closeOutput()
		return r.waitErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *processRunner) Kill(context.Context) error {
	// go-plugin 在 Wait 前等待输出读取结束。关掉宿主的读端，解除孙进程
	// 持有写端时对 go-plugin 清理的阻塞。
	defer r.closeOutput()
	if r.cmd.Process != nil {
		if err := r.cmd.Process.Kill(); !errors.Is(err, os.ErrProcessDone) {
			return err
		}
	}
	return nil
}

func (r *processRunner) closeOutput() {
	if r.stdout != nil {
		_ = r.stdout.Close()
		_ = r.stderr.Close()
	}
}

func (r *processRunner) ID() string {
	if r.cmd.Process == nil {
		return ""
	}
	return strconv.Itoa(r.cmd.Process.Pid)
}

func (r *processRunner) Name() string                    { return r.cmd.Path }
func (r *processRunner) Stdout() io.ReadCloser           { return r.stdout }
func (r *processRunner) Stderr() io.ReadCloser           { return r.stderr }
func (r *processRunner) Diagnose(context.Context) string { return "" }

func (*processRunner) PluginToHost(network, address string) (string, string, error) {
	return network, address, nil
}

func (*processRunner) HostToPlugin(network, address string) (string, string, error) {
	return network, address, nil
}
