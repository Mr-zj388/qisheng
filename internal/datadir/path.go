package datadir

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
)

// Resolve 统一解析控制台、桌面版和命令行客户端的数据目录。
func Resolve(flagValue string) (string, error) {
	dir := cmp.Or(flagValue, os.Getenv("QISHENG_DATA_DIR"))
	if dir == "" {
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData == "" {
			return "", fmt.Errorf("缺少 LOCALAPPDATA，无法确定默认数据目录，请使用 --data-dir")
		}
		dir = filepath.Join(localAppData, "Qisheng")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("解析数据目录 %q: %w", dir, err)
	}
	return absolute, nil
}

const socketPathLimit = 108

// HTTPOriginHeader 把本机套接字响应与同一实例的浏览器地址关联起来。
const HTTPOriginHeader = "X-Qisheng-Http-Origin"

func socketPath(dataDir string) (string, error) {
	path := filepath.Join(dataDir, "run", "qisheng.sock")
	if len(path)+1 > socketPathLimit {
		return "", fmt.Errorf("本机套接字路径 %q 超过 AF_UNIX 的 %d 字节限制（含结尾），请使用更短的数据目录", path, socketPathLimit)
	}
	return path, nil
}
