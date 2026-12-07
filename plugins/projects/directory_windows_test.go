package projects

import (
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func TestWindowsRejectsNetworkDirectoryBeforeStat(t *testing.T) {
	for _, path := range []string{
		"\\\\server\\share\\project",
		"//server/share/project",
		"\\\\?\\UNC\\server\\share\\project",
		"//?/unc/server/share/project",
		"\\\\.\\UNC\\server\\share\\project",
		"\\??\\UNC\\server\\share\\project",
	} {
		t.Run(path, func(t *testing.T) {
			_, err := statWindowsDirectory(filepath.Clean(path), func(*uint16) uint32 {
				t.Fatal("UNC 路径触发了卷类型查询")
				return 0
			}, func(string) (fs.FileInfo, error) {
				t.Fatal("UNC 路径触发了文件系统访问")
				return nil, nil
			})
			if !errors.Is(err, errLocalDirectory) {
				t.Fatalf("UNC 路径应返回本地目录校验错误：%v", err)
			}
		})
	}
	for _, path := range []string{"z:\\project", "\\\\?\\z:\\project", "\\\\.\\z:\\project"} {
		t.Run(path, func(t *testing.T) {
			_, err := statWindowsDirectory(filepath.Clean(path), func(root *uint16) uint32 {
				if got := windows.UTF16PtrToString(root); got != "Z:\\" {
					t.Fatalf("应查询映射盘的根目录，实际 %q", got)
				}
				return windows.DRIVE_REMOTE
			}, func(string) (fs.FileInfo, error) {
				t.Fatal("映射网络盘触发了文件系统访问")
				return nil, nil
			})
			if !errors.Is(err, errLocalDirectory) {
				t.Fatalf("映射网络盘应返回本地目录校验错误：%v", err)
			}
		})
	}
}

func TestWindowsChecksLocalVolumeBeforeStat(t *testing.T) {
	for _, tt := range []struct{ path, root string }{
		{"c:\\project", "C:\\"},
		{"\\\\?\\c:\\project", "C:\\"},
		{"\\\\?\\Volume{bfb7e065-6746-4ddb-b4d1-f88b601e3981}\\project", "\\\\?\\VOLUME{BFB7E065-6746-4DDB-B4D1-F88B601E3981}\\"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			_, err := statWindowsDirectory(tt.path, func(root *uint16) uint32 {
				if got := windows.UTF16PtrToString(root); got != tt.root {
					t.Fatalf("卷根路径 %q，预期 %q", got, tt.root)
				}
				return windows.DRIVE_FIXED
			}, func(path string) (fs.FileInfo, error) {
				if path != tt.path {
					t.Fatalf("检查卷类型后应保留登记路径，实际 %q", path)
				}
				return nil, fs.ErrNotExist
			})
			if !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("本地卷应继续检查目录是否存在：%v", err)
			}
		})
	}
}
