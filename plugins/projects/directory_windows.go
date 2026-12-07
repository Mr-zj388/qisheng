package projects

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
)

func statLocalDirectory(directory string) (fs.FileInfo, error) {
	return statWindowsDirectory(directory, windows.GetDriveType, os.Stat)
}

func statWindowsDirectory(directory string, driveType func(*uint16) uint32, stat func(string) (fs.FileInfo, error)) (fs.FileInfo, error) {
	volume := strings.ToUpper(filepath.VolumeName(directory))
	root := volume
	// 长路径的盘符仍需查询普通盘符的卷类型，避免绕过映射网络盘检查。
	if strings.HasPrefix(volume, "\\\\?\\") || strings.HasPrefix(volume, "\\\\.\\") || strings.HasPrefix(volume, "\\??\\") {
		root = volume[4:]
	}
	switch {
	case len(root) == 2 && root[0] >= 'A' && root[0] <= 'Z' && root[1] == ':':
	case strings.HasPrefix(volume, "\\\\?\\VOLUME{") && strings.HasSuffix(root, "}"):
		if _, err := uuid.Parse(root[len("VOLUME{") : len(root)-1]); err != nil {
			return nil, errLocalDirectory
		}
		root = volume
	default:
		// UNC（含长路径写法）和其他设备命名空间不进入 Win32 卷查询或 Stat。
		return nil, errLocalDirectory
	}
	if driveType(windows.StringToUTF16Ptr(root+"\\")) == windows.DRIVE_REMOTE {
		return nil, errLocalDirectory
	}
	return stat(directory)
}
