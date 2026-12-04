package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
)

func main() {
	path := flag.String("script", "", "假模型的 JSON 剧本文件")
	flag.Parse()
	if *path == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*path); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开假模型剧本: %w", err)
	}
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var script *fakemodel.Script
	decodeErr := decoder.Decode(&script)
	if decodeErr == nil {
		if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
			decodeErr = errors.New("文件必须只包含一个 JSON 对象")
		}
	}
	if err := errors.Join(decodeErr, file.Close()); err != nil {
		return fmt.Errorf("读取假模型剧本: %w", err)
	}
	if script == nil {
		return errors.New("假模型剧本必须是 JSON 对象")
	}
	handler, err := fakemodel.New(*script, nil)
	if err != nil {
		return fmt.Errorf("校验假模型剧本: %w", err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("监听假模型端口: %w", err)
	}
	if _, err := fmt.Fprintln(os.Stdout, listener.Addr()); err != nil {
		return fmt.Errorf("写出假模型监听地址: %w", errors.Join(err, listener.Close()))
	}
	server := http.Server{Handler: handler}
	return fmt.Errorf("运行假模型服务: %w", server.Serve(listener))
}
