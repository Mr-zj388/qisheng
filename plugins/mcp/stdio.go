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
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

// IOTransport 进入系统管道写入后不再检查 ctx。只在写入期间绑定取消，
// 已经发完请求、正在等待响应的正常会话仍由 SDK 处理取消。
type stdioTransport struct {
	protocol.IOTransport
	stop func() error
}

func (t *stdioTransport) Connect(ctx context.Context) (protocol.Connection, error) {
	conn, err := t.IOTransport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &stdioConnection{Connection: conn, stop: t.stop}, nil
}

type stdioConnection struct {
	protocol.Connection
	stop func() error
}

func (c *stdioConnection) Write(ctx context.Context, msg jsonrpc.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	disarm := context.AfterFunc(ctx, func() { _ = c.stop() })
	defer disarm()
	return c.Connection.Write(ctx, msg)
}

// 不把插件宿主的握手变量、代理凭据等环境交给外部程序。
func commandEnv(env, secretEnv map[string]string) []string {
	names := []string{"PATH", "HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "TMPDIR", "LANG", "USER"}
	if runtime.GOOS == "windows" {
		names = []string{
			"USERNAME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "HOMEDRIVE", "HOMEPATH",
			"ProgramFiles", "ProgramData", "SystemDrive", "TEMP", "TMP", "SYSTEMROOT", "COMSPEC", "PATH",
		}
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
func (h *handler) startStdio(s *server, secretEnv map[string]string) (*stdioTransport, func(), error) {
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
	return &stdioTransport{IOTransport: protocol.IOTransport{Reader: stdout, Writer: stdin, MaxLineLength: maxMessageBytes}, stop: stop}, shutdown, nil
}
