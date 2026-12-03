package datadir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// 两段字节锁都位于元数据之后。第一段决定实例归属，第二段协调元数据读写。
var (
	instanceLock = windows.Overlapped{OffsetHigh: 1}
	metadataLock = windows.Overlapped{OffsetHigh: 1, Offset: 1}
)

// InstanceInfo 是正在运行的实例记录。HTTP 端口为 0 表示尚未发布。
type InstanceInfo struct {
	PID              uint32    `json:"pid"`
	ProcessStartedAt time.Time `json:"process_started_at"`
	Profile          string    `json:"profile"`
	Version          string    `json:"version"`
	HTTPPort         int       `json:"http_port"`
	StartedAt        time.Time `json:"started_at"`
	Elevated         bool      `json:"elevated"`
}

// InstanceRunningError 携带已有实例的身份，供应用入口决定如何处理。
type InstanceRunningError struct {
	Info           InstanceInfo
	CallerElevated bool
}

func (e *InstanceRunningError) Error() string {
	message := fmt.Sprintf("数据目录已由 PID %d 的实例使用，正在运行的组合为 %q", e.Info.PID, e.Info.Profile)
	if hint := e.Info.elevationHint(e.CallerElevated); hint != "" {
		message += "。" + hint
	}
	return message
}

func (i InstanceInfo) elevationHint(callerElevated bool) string {
	if callerElevated == i.Elevated {
		return ""
	}
	if i.Elevated {
		return "当前以普通权限启动，已有实例以管理员身份运行，请以管理员身份重新运行"
	}
	return "当前以管理员身份启动，已有实例以普通权限运行，请以普通权限重新运行"
}

// Instance 持有运行目录句柄和排他锁，直到内核完成关停。
type Instance struct {
	file     *os.File
	runDir   windows.Handle
	path     string
	identity processIdentity
	info     InstanceInfo
}

// Profile 返回启动时选定的组合名称。
func (i *Instance) Profile() string { return i.info.Profile }

// Acquire 保护运行目录并为当前进程取得实例锁。
func Acquire(ctx context.Context, dataDir, profile, version string) (_ *Instance, err error) {
	if _, err := socketPath(dataDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录 %q: %w", dataDir, err)
	}
	path, dir, identity, err := openRun(dataDir, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, windows.CloseHandle(dir))
		}
	}()
	file, err := openLockFile(filepath.Dir(path), windows.GENERIC_READ|windows.GENERIC_WRITE, windows.OPEN_ALWAYS)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, file.Close())
		}
	}()
	if err := acquireLock(ctx, file, identity.elevated); err != nil {
		return nil, err
	}
	started, err := processStartTime(windows.CurrentProcess())
	if err != nil {
		return nil, err
	}
	instance := &Instance{
		file: file, runDir: dir, path: path, identity: identity,
		info: InstanceInfo{
			PID: windows.GetCurrentProcessId(), ProcessStartedAt: started, Profile: profile,
			Version: version, StartedAt: time.Now().UTC(), Elevated: identity.elevated,
		},
	}
	if err := instance.PublishHTTPPort(0); err != nil {
		return nil, err
	}
	return instance, nil
}

func acquireLock(ctx context.Context, file *os.File, elevated bool) error {
	// 并发启动时，先拿到锁的进程可能还没写完实例记录。
	deadline, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	handle := windows.Handle(file.Fd())
	for {
		offset := instanceLock
		err := windows.LockFileEx(handle, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &offset)
		if err == nil {
			return nil
		}
		if !errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			return fmt.Errorf("获取实例锁 %q: %w", file.Name(), err)
		}
		info, err := readInstance(file)
		if err == nil {
			return &InstanceRunningError{Info: info, CallerElevated: elevated}
		}
		select {
		case <-deadline.Done():
			return fmt.Errorf("数据目录已被占用，无法读取正在运行的实例: %w", err)
		case <-ticker.C:
		}
	}
}

// PublishHTTPPort 更新当前实例的 TCP 端口。
func (i *Instance) PublishHTTPPort(port int) error {
	info := i.info
	info.HTTPPort = port
	buf, err := json.Marshal(info)
	if err != nil {
		return fmt.Errorf("编码实例记录: %w", err)
	}
	err = withMetadataLock(i.file, windows.LOCKFILE_EXCLUSIVE_LOCK, func() error {
		if _, err := i.file.WriteAt(append(buf, '\n'), 0); err != nil {
			return err
		}
		return i.file.Truncate(int64(len(buf) + 1))
	})
	if err != nil {
		return fmt.Errorf("写入实例记录 %q: %w", i.file.Name(), err)
	}
	return nil
}

// Close 清空实例记录并释放文件锁和目录句柄。
func (i *Instance) Close() error {
	clearErr := withMetadataLock(i.file, windows.LOCKFILE_EXCLUSIVE_LOCK, func() error { return i.file.Truncate(0) })
	if err := errors.Join(clearErr, i.file.Close(), windows.CloseHandle(i.runDir)); err != nil {
		return fmt.Errorf("释放实例锁: %w", err)
	}
	return nil
}

// ReadInstance 读取实例记录并用进程启动时间排除已退出或 PID 被复用的进程。
func ReadInstance(dataDir string) (info InstanceInfo, err error) {
	path, dir, _, err := openRun(dataDir, false)
	if err != nil {
		return info, err
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(dir)) }()
	return readInstanceInRunDir(filepath.Dir(path))
}

// 调用方持有已校验的运行目录句柄。
func readInstanceInRunDir(runDir string) (info InstanceInfo, err error) {
	file, err := openLockFile(runDir, windows.GENERIC_READ, windows.OPEN_EXISTING)
	if err != nil {
		return info, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	return readInstance(file)
}

func openLockFile(runDir string, access, disposition uint32) (*os.File, error) {
	path := filepath.Join(runDir, "kernel.lock")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, disposition, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, fmt.Errorf("打开实例锁 %q: %w", path, err)
	}
	return os.NewFile(uintptr(handle), path), nil
}

func readInstance(file *os.File) (InstanceInfo, error) {
	var info InstanceInfo
	if err := withMetadataLock(file, 0, func() error {
		reader := io.NewSectionReader(file, 0, 64*1024)
		return json.NewDecoder(reader).Decode(&info)
	}); err != nil {
		return info, fmt.Errorf("读取实例记录 %q: %w", file.Name(), err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, info.PID)
	if err != nil {
		return info, fmt.Errorf("查询实例进程 PID %d: %w", info.PID, err)
	}
	defer func() { _ = windows.CloseHandle(process) }()
	started, err := processStartTime(process)
	if err != nil {
		return info, err
	}
	state, err := windows.WaitForSingleObject(process, 0)
	if err != nil {
		return info, fmt.Errorf("查询实例进程状态: %w", err)
	}
	if state != uint32(windows.WAIT_TIMEOUT) || !info.ProcessStartedAt.Equal(started) {
		return info, fmt.Errorf("实例进程 PID %d 已退出: %w", info.PID, os.ErrNotExist)
	}
	return info, nil
}

func withMetadataLock(file *os.File, flags uint32, run func() error) error {
	handle := windows.Handle(file.Fd())
	offset := metadataLock
	if err := windows.LockFileEx(handle, flags, 0, 1, 0, &offset); err != nil {
		return err
	}
	return errors.Join(run(), windows.UnlockFileEx(handle, 0, 1, 0, &offset))
}

func processStartTime(process windows.Handle) (time.Time, error) {
	var created, exited, kernelTime, userTime windows.Filetime
	if err := windows.GetProcessTimes(process, &created, &exited, &kernelTime, &userTime); err != nil {
		return time.Time{}, fmt.Errorf("读取进程启动时间: %w", err)
	}
	return time.Unix(0, created.Nanoseconds()).UTC(), nil
}

type processIdentity struct {
	sid      *windows.SID
	elevated bool
}

func (i processIdentity) matches(peer processIdentity) bool {
	return i.elevated == peer.elevated && i.sid.Equals(peer.sid)
}

func tokenIdentity(token windows.Token) (processIdentity, error) {
	user, err := token.GetTokenUser()
	if err != nil {
		return processIdentity{}, fmt.Errorf("读取进程用户: %w", err)
	}
	var elevated, size uint32
	if err := windows.GetTokenInformation(token, windows.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), uint32(unsafe.Sizeof(elevated)), &size); err != nil {
		return processIdentity{}, fmt.Errorf("读取进程提权状态: %w", err)
	}
	return processIdentity{sid: user.User.Sid, elevated: elevated != 0}, nil
}

func openRun(dataDir string, create bool) (string, windows.Handle, processIdentity, error) {
	physical, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return "", 0, processIdentity{}, fmt.Errorf("解析数据目录 %q: %w", dataDir, err)
	}
	path, err := socketPath(physical)
	if err != nil {
		return "", 0, processIdentity{}, err
	}
	identity, err := tokenIdentity(windows.GetCurrentProcessToken())
	if err != nil {
		return "", 0, processIdentity{}, err
	}
	dir, err := validateRunDirectory(filepath.Dir(path), identity.sid, create)
	return path, dir, identity, err
}
