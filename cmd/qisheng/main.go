package main

import (
	"fmt"
	"os"

	"github.com/Mr-zj388/qisheng/plugins/server"
)

// version 由构建命令通过链接参数设置。
var version = "0.0.0-dev"

func main() {
	if err := newRootCommand(server.New(version)).Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
