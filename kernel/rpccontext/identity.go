// Package rpccontext 为 SDK 提供 RPC 身份的只读访问。
package rpccontext

import (
	"context"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/kernel/internal/rpccontext"
)

func CallerID(ctx context.Context) string {
	return rpccontext.CallerID(ctx)
}

func Requester(ctx context.Context) *commonv1.Requester {
	return rpccontext.Requester(ctx)
}
