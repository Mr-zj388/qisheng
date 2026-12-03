package sdk

import (
	"context"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/kernel/rpccontext"
)

// CallerID 返回内核在当前 RPC 上下文中标记的调用方插件 ID。
// 没有调用方时返回空字符串。
func CallerID(ctx context.Context) string {
	return rpccontext.CallerID(ctx)
}

// Requester 返回当前请求者及其客户端的副本，可直接用于审计。
// 上下文没有请求者时返回系统。
func Requester(ctx context.Context) *commonv1.Requester {
	return rpccontext.Requester(ctx)
}
