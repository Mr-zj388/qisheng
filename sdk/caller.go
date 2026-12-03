package sdk

import (
	"context"

	"github.com/Mr-zj388/qisheng/internal/rpccontext"
)

// CallerID 返回内核在当前 RPC 上下文中标记的调用方插件 ID。
// 没有调用方时返回空字符串。
func CallerID(ctx context.Context) string {
	return rpccontext.CallerID(ctx)
}
