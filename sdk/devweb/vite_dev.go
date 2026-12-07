//go:build dev

// Package devweb 保存开发启动器与前端插件之间的 Vite 地址和路径约定。
package devweb

import (
	"fmt"
	"os"
	"strconv"
	"sync"
)

const (
	Base      = "/plugins/shell/dev/"
	IndexPath = Base + "plugins/shell/web/index.html"
	HMRPath   = Base + "hmr"
)

// PluginEntry 返回插件在开发模式下声明的前端入口。
func PluginEntry(id string) string { return "/plugins/" + id + "/dev/index.js" }

// PluginSources 返回插件通过 Vite 提供的源码路径前缀。
func PluginSources(id string) string { return Base + "plugins/" + id + "/web/src/" }

// Origin 读取启动器传入的端口。空值表示未启用 Vite。
var Origin = sync.OnceValues(func() (string, error) {
	const key = "QISHENG_VITE_PORT"
	value := os.Getenv(key)
	if value == "" {
		return "", nil
	}
	port, err := strconv.ParseUint(value, 10, 16)
	if err != nil || port == 0 {
		return "", fmt.Errorf("%s 必须是有效的本机 TCP 端口", key)
	}
	return "http://127.0.0.1:" + strconv.FormatUint(port, 10), nil
})
