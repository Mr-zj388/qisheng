package kernel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
)

func CloseProcessHostBridgeForTest(host sdk.Host) error {
	return host.(*processHost).bridge.Close()
}

func TestProcessPluginFailedStartRemovesSocketDir(t *testing.T) {
	tmp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, tmp)
	}
	const existingDir = "plugin-dir-existing"
	if err := os.Mkdir(filepath.Join(tmp, existingDir), 0o700); err != nil {
		t.Fatal(err)
	}
	runtime := &processRuntime{
		command: ProcessCommand{Path: filepath.Join(tmp, "missing-plugin.exe")}, timeout: 5 * time.Second,
		releaseHost: func() {}, host: &pluginHost{logger: slog.New(slog.NewTextHandler(io.Discard, nil))},
	}
	if err := runtime.start(t.Context()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("期望插件命令不存在，实际 %v", err)
	}
	if err := runtime.stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != existingDir {
		t.Fatalf("应只保留原有目录 %q，实际目录内容 %v", existingDir, entries)
	}
}

func TestPluginHandshakeAddressIsLocal(t *testing.T) {
	runtime := &processRunner{socketDir: t.TempDir()}
	for _, test := range []struct {
		name, network, address string
		allowed                bool
	}{
		{name: "IPv4 回环", network: "tcp", address: "127.0.0.1:7234", allowed: true},
		{name: "IPv6 回环", network: "tcp", address: "[::1]:7234", allowed: true},
		{name: "非回环 IPv4", network: "tcp", address: "192.0.2.3:7234"},
		{name: "非回环 IPv6", network: "tcp", address: "[2001:db8::3]:7234"},
		{name: "未指定 IP", network: "tcp", address: "0.0.0.0:7234"},
		{name: "主机名", network: "tcp", address: "localhost:7234"},
		{name: "无端口", network: "tcp", address: "127.0.0.1"},
		{name: "零端口", network: "tcp", address: "127.0.0.1:0"},
		{name: "其他目录套接字", network: "unix", address: filepath.Join(t.TempDir(), "plugin.sock")},
		{name: "相对套接字", network: "unix", address: "plugin.sock"},
		{name: "其他网络", network: "udp", address: "127.0.0.1:7234"},
	} {
		t.Run(test.name, func(t *testing.T) {
			net, addr, err := runtime.PluginToHost(test.network, test.address)
			if test.allowed {
				if err != nil || net != test.network || addr != test.address {
					t.Fatalf("应接受 %s %q，实际为 %s %q，错误 %v", test.network, test.address, net, addr, err)
				}
			} else if err == nil {
				t.Fatalf("接受了无效的插件握手地址 %s %q", net, addr)
			}
		})
	}
}

// StartWithChildProcessStateForTest 暴露单插件关停时的 OS 退出状态，仅用于集成测试。
func StartWithChildProcessStateForTest(ctx context.Context, logger *slog.Logger, plugin sdk.Plugin, options Options) (func() (*os.ProcessState, error), error) {
	k, err := launch(ctx, logger, []sdk.Plugin{plugin}, options)
	if err != nil {
		return nil, err
	}
	if err := <-k.started; err != nil {
		<-k.closed
		return nil, k.err
	}
	runtime := k.plugins[0].attempt.runtime.(*processRuntime)
	return func() (*os.ProcessState, error) {
		k.cancel(context.Canceled)
		<-k.closed
		select {
		case <-runtime.process.exited:
			return runtime.process.cmd.ProcessState, k.err
		default:
			return nil, k.err
		}
	}, nil
}
