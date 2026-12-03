package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"

	"github.com/Mr-zj388/qisheng/internal/datadir"
)

func newLocalHTTPClient(dataDir string) *http.Client {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return datadir.DialContext(ctx, dataDir)
	}}
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func localConnectionError(err error) error {
	if errors.Is(err, os.ErrPermission) {
		return fmt.Errorf("无法连接运行中的奇胜: %w", err)
	}
	return fmt.Errorf("无法连接运行中的奇胜，请先运行 qisheng serve 或启动桌面版: %w", err)
}
