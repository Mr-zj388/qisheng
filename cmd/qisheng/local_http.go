package main

import (
	"context"
	"net"
	"net/http"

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
