package datadir

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows SDK 的 afunix.h 定义为 _WSAIOR(IOC_VENDOR, 256)。
const sioAFUnixGetPeerPID = 0x58000100

// Listen 在持有实例锁期间清理残留地址并监听本机套接字。
func (i *Instance) Listen() (net.Listener, error) {
	if info, err := os.Lstat(i.path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("本机套接字路径 %q 已被其他文件占用", i.path)
		}
		if err := os.Remove(i.path); err != nil {
			return nil, fmt.Errorf("删除残留本机套接字 %q: %w", i.path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("检查本机套接字路径 %q: %w", i.path, err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: i.path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("监听本机套接字 %q: %w", i.path, err)
	}
	return &localListener{UnixListener: listener, identity: i.identity}, nil
}

type localListener struct {
	*net.UnixListener
	identity processIdentity
}

func (l *localListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if err := checkPeer(conn, l.identity); err != nil {
			_ = conn.Close()
			continue
		}
		return conn, nil
	}
}

// DialContext 连接同一用户且提权状态一致的实例。
func DialContext(ctx context.Context, dataDir string) (net.Conn, error) {
	path, dir, identity, err := openRun(dataDir, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(dir) }()
	info, err := readInstanceInRunDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	if hint := info.elevationHint(identity.elevated); hint != "" {
		return nil, fmt.Errorf("%s: %w", hint, os.ErrPermission)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("连接本机套接字 %q: %w", path, err)
	}
	if err := checkPeer(conn.(*net.UnixConn), identity); err != nil {
		return nil, errors.Join(fmt.Errorf("验证本机套接字服务端: %w", err), conn.Close())
	}
	return conn, nil
}

func checkPeer(conn *net.UnixConn, identity processIdentity) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var pid, size uint32
	var queryErr error
	if err := raw.Control(func(fd uintptr) {
		queryErr = windows.WSAIoctl(windows.Handle(fd), sioAFUnixGetPeerPID, nil, 0,
			(*byte)(unsafe.Pointer(&pid)), uint32(unsafe.Sizeof(pid)), &size, nil, 0)
	}); err != nil {
		return err
	}
	if queryErr != nil {
		return fmt.Errorf("查询本机套接字对端 PID: %w", queryErr)
	}
	if pid == 0 {
		return fmt.Errorf("本机套接字未返回对端 PID")
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("打开本机套接字对端进程: %w", err)
	}
	defer func() { _ = windows.CloseHandle(process) }()
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return fmt.Errorf("打开本机套接字对端令牌: %w", err)
	}
	defer func() { _ = token.Close() }()
	peer, err := tokenIdentity(token)
	if err != nil {
		return err
	}
	if !identity.matches(peer) {
		return fmt.Errorf("本机套接字要求两端属于同一用户且提权状态一致: %w", os.ErrPermission)
	}
	return nil
}
