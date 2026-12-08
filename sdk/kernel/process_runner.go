package kernel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

type processRunner struct {
	cmd              *exec.Cmd
	processCtx       context.Context
	socketDir        string
	stdout, stderr   *os.File
	killTree         func() error
	exited           chan struct{}
	waitErr          error
	output           *processOutput
	outputCloseTimer *time.Timer
}

func (r *processRunner) Start(ctx context.Context) (err error) {
	defer func() {
		if err != nil && r.socketDir != "" {
			// 命令未启动时 go-plugin 无法按 PID 清理。此时套接字目录应为空。
			if removeErr := os.Remove(r.socketDir); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("清理插件套接字目录: %w", removeErr))
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.processCtx.Err(); err != nil {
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
	killTree, err := startProcessTree(r.cmd)
	if err != nil {
		r.closeOutput()
		return err
	}
	r.killTree = sync.OnceValue(killTree)
	// 握手仍在等待时也能清理进程树，解除孙进程持有的套接字及输出管道。
	stopKilling := context.AfterFunc(r.processCtx, func() { _ = r.killTree() })
	// 直接交给命令的是文件描述符。Wait 只等直系进程，并不读取输出管道。
	r.exited = make(chan struct{})
	go func() {
		r.waitErr = r.cmd.Wait()
		stopKilling()
		// 插件退出后也可能有存活的孙进程。先清理它们，再交给监督重启。
		r.waitErr = errors.Join(r.waitErr, r.killTree())
		// 等 go-plugin 读到 EOF。若写端仍被占用，限时关闭读端以解除清理阻塞。
		r.outputCloseTimer = time.AfterFunc(nativeOutputDrainTimeout, r.closeOutput)
		close(r.exited)
	}()
	return nil
}

func (r *processRunner) Wait(ctx context.Context) error {
	select {
	case <-r.exited:
		// go-plugin 在结束两条管道的读取后才调用 Wait。
		r.outputCloseTimer.Stop()
		r.closeOutput()
		return r.waitErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *processRunner) Kill(context.Context) error { return r.killTree() }

func (r *processRunner) closeOutput() {
	if r.stdout != nil {
		_ = r.stdout.Close()
		_ = r.stderr.Close()
	}
}

func (r *processRunner) ID() string {
	if r.exited == nil {
		return ""
	}
	return strconv.Itoa(r.cmd.Process.Pid)
}

func (r *processRunner) Name() string          { return r.cmd.Path }
func (r *processRunner) Stdout() io.ReadCloser { return r.stdout }
func (r *processRunner) Stderr() io.ReadCloser {
	return &nativeStderrReader{ReadCloser: r.stderr, output: r.output}
}
func (r *processRunner) Diagnose(context.Context) string { return "" }

type nativeStderrReader struct {
	io.ReadCloser
	output *processOutput
	done   sync.Once
}

func (r *nativeStderrReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		r.output.tail.append(p[:n])
	}
	if err != nil {
		r.done.Do(func() { close(r.output.nativeReadDone) })
	}
	return n, err
}

func (r *processRunner) PluginToHost(network, address string) (string, string, error) {
	switch network {
	case "tcp":
		host, port, err := net.SplitHostPort(address)
		if err == nil && net.ParseIP(host).IsLoopback() {
			if parsed, err := strconv.ParseUint(port, 10, 16); err == nil && parsed != 0 {
				return network, address, nil
			}
		}
	case "unix":
		// 非 Windows 的 go-plugin 在本实例目录下创建本地 Unix 套接字。
		if r.socketDir != "" && filepath.IsAbs(address) && filepath.Clean(address) == address && filepath.Dir(address) == filepath.Clean(r.socketDir) {
			if info, err := os.Lstat(address); err == nil && info.Mode()&os.ModeSocket != 0 {
				return network, address, nil
			}
		}
	}
	return "", "", fmt.Errorf("插件握手地址必须是回环 TCP 端点或本实例的 Unix 套接字，实际为 %s %q", network, address)
}

func (*processRunner) HostToPlugin(network, address string) (string, string, error) {
	return network, address, nil
}
