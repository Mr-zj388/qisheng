package mcp

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/proctree"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// 不把插件宿主的握手变量、代理凭据等环境交给外部程序。
func commandEnv(env, secretEnv map[string]string) []string {
	names := []string{"PATH", "HOME", "TMPDIR", "LANG", "USER"}
	if runtime.GOOS == "windows" {
		names = []string{"PATH", "SYSTEMROOT", "TEMP", "TMP", "SYSTEMDRIVE", "LOCALAPPDATA", "COMSPEC"}
	}
	vars := make([]string, 0, len(names)+len(env)+len(secretEnv))
	for _, name := range names {
		if value, ok := os.LookupEnv(name); ok {
			vars = append(vars, name+"="+value)
		}
	}
	for _, values := range []map[string]string{env, secretEnv} {
		for k, v := range values {
			vars = append(vars, k+"="+v)
		}
	}
	return vars
}

// 先把进程绑定到受控进程树，再把父端管道交给 MCP SDK。
func (h *handler) startStdio(s *server, secretEnv map[string]string) (*protocol.IOTransport, func(), error) {
	c := s.info.Config
	cmd := exec.Command(c.Command, c.Args...)
	cmd.Dir = c.Cwd
	cmd.Env = commandEnv(c.Env, secretEnv)
	in, stdin, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = in.Close() }()
	stdout, out, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, nil, err
	}
	defer func() { _ = out.Close() }()
	stderr, logPipe, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, nil, err
	}
	defer func() { _ = logPipe.Close() }()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, logPipe
	stop, err := proctree.Start(cmd)
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, nil, err
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		n, _ := io.Copy(io.Discard, stderr)
		if n > 0 {
			h.logger.DebugContext(s.ctx, "MCP 子进程标准错误输出", "server_id", s.info.Id, "bytes", n)
		}
	}()
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		// 直系进程先退出时，仍要回收持有管道的后代。
		if err := stop(); err != nil {
			h.logger.WarnContext(s.ctx, "回收 MCP 进程树失败", "error", err)
		}
		close(exited)
	}()
	shutdown := sync.OnceFunc(func() {
		// 先关闭输入，给子进程一秒退出时间，再强制回收整棵树。
		grace, cancel := context.WithTimeout(context.WithoutCancel(s.ctx), time.Second)
		defer cancel()
		context.AfterFunc(grace, func() { _ = stop() })
		_ = stdin.Close()
		<-exited
		_ = stdout.Close()
		_ = stderr.Close()
		<-drained
	})
	context.AfterFunc(s.ctx, shutdown)
	return &protocol.IOTransport{Reader: stdout, Writer: stdin, MaxLineLength: maxMessageBytes}, shutdown, nil
}
