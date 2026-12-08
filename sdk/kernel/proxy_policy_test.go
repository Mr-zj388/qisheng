package kernel

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestBusinessProxyRejectsPlatformRPCs(t *testing.T) {
	for _, method := range []string{
		"/plugin.GRPCController/Shutdown",
		"/plugin.GRPCBroker/StartStream",
		"/plugin.GRPCStdio/StreamStdio",
		"/grpc.health.v1.Health/Check",
		"/grpc.reflection.v1.ServerReflection/ServerReflectionInfo",
	} {
		t.Run(method, func(t *testing.T) {
			conn := &unexpectedProxyTarget{}
			if err := proxyRPC(t.Context(), nil, conn, method); status.Code(err) != codes.PermissionDenied || conn.called {
				t.Fatalf("代理应在转发前拒绝平台 RPC，实际错误 %v，已尝试转发 %t", err, conn.called)
			}
		})
	}
}

type unexpectedProxyTarget struct {
	grpc.ClientConnInterface
	called bool
}

func (c *unexpectedProxyTarget) NewStream(context.Context, *grpc.StreamDesc, string, ...grpc.CallOption) (grpc.ClientStream, error) {
	c.called = true
	return nil, errors.New("代理试图调用平台服务")
}
