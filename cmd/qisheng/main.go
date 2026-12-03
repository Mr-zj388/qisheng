package main

import (
	"fmt"
	"os"
)

// version 由构建命令通过链接参数设置。
var version = "0.0.0-dev"

func main() {
	if err := newRootCommand().Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
