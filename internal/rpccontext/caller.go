package rpccontext

import "context"

type callerKey struct{}

// WithCaller 由内核传输层写入这一次调用的插件 ID。
func WithCaller(ctx context.Context, pluginID string) context.Context {
	return context.WithValue(ctx, callerKey{}, pluginID)
}

func CallerID(ctx context.Context) string {
	id, _ := ctx.Value(callerKey{}).(string)
	return id
}
