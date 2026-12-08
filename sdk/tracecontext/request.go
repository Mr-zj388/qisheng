// Package tracecontext 保存跨 HTTP 和 RPC 使用的诊断请求 ID。
package tracecontext

import (
	"context"

	"google.golang.org/grpc/metadata"
)

// MetadataKey 是 RPC 传递诊断请求 ID 使用的键。
const MetadataKey = "qisheng-request-id"

type requestIDKey struct{}

func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

func RequestID(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// OutgoingContext 将当前请求的诊断 ID 附入出站 RPC。
func OutgoingContext(ctx context.Context) context.Context {
	if id := RequestID(ctx); id != "" {
		md, _ := metadata.FromOutgoingContext(ctx)
		if md == nil {
			md = metadata.MD{}
		}
		md.Set(MetadataKey, id)
		return metadata.NewOutgoingContext(ctx, md)
	}
	return ctx
}
