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
	Base          = "/plugins/shell/dev/"
	IndexPath     = Base + "plugins/shell/web/index.html"
	SystemEntry   = "/plugins/system/dev/index.js"
	SystemSources = Base + "plugins/system/web/src/"
	EgressEntry   = "/plugins/egress/dev/index.js"
	EgressSources = Base + "plugins/egress/web/src/"
	HMRPath       = Base + "hmr"
)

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
