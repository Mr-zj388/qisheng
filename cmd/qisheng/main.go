package main

import (
	"fmt"
	"os"

	"github.com/Mr-zj388/qisheng/plugins/server"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/spf13/cobra"
)

// version 由构建命令通过链接参数设置。
var version = "0.0.0-dev"

func main() {
	os.Exit(runConsole(newRootCommand(profiles.Load, server.New(version))))
}

func runConsole(root *cobra.Command) int {
	if err := root.Execute(); err != nil {
		_, _ = fmt.Fprintln(root.ErrOrStderr(), err)
		return 1
	}
	return 0
}
