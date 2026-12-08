package kernel

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func replacePluginState(source, destination string) error {
	from, err := pluginStateWindowsPath(source)
	if err != nil {
		return err
	}
	to, err := pluginStateWindowsPath(destination)
	if err != nil {
		return err
	}
	// Go 的 os.Rename 只传 MOVEFILE_REPLACE_EXISTING。状态文件替换还要求写穿落盘后再返回。
	flags := uint32(windows.MOVEFILE_REPLACE_EXISTING | windows.MOVEFILE_WRITE_THROUGH)
	if err := windows.MoveFileEx(from, to, flags); err != nil {
		return &os.LinkError{Op: "MoveFileEx", Old: source, New: destination, Err: err}
	}
	return nil
}

func pluginStateWindowsPath(path string) (*uint16, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// 保留 os.CreateTemp 支持的长路径，在直接调用 Win32 API 前补齐前缀。
	switch {
	case len(path) < 248, strings.HasPrefix(path, `\\?\`), strings.HasPrefix(path, `\??\`), strings.HasPrefix(path, `\\.\`):
	case strings.HasPrefix(path, `\\`):
		path = `\\?\UNC\` + path[2:]
	default:
		path = `\\?\` + path
	}
	return windows.UTF16PtrFromString(path)
}
