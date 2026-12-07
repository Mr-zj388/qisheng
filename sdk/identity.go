package sdk

import (
	"context"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

const (
	// IdentityMetadataPrefix 是内核保留的调用身份 metadata 前缀。
	// 插件自报的该前缀下的全部键值会在每一跳被内核清除。
	IdentityMetadataPrefix = "qisheng-identity-"
	// IdentityCallerIDKey 保存内核写入的调用方插件 ID。
	IdentityCallerIDKey = IdentityMetadataPrefix + "caller-id"
	// IdentityRequesterKey 保存内核写入的请求者只读副本（Protobuf 二进制编码）。
	IdentityRequesterKey = IdentityMetadataPrefix + "requester-bin"
	// IdentityRequesterHandleKey 保存内核签发、绑定到当前插件实例的请求者句柄。
	IdentityRequesterHandleKey = IdentityMetadataPrefix + "requester-handle"
)

// CallerID 返回内核在当前 RPC 入站 metadata 中标记的调用方插件 ID。
// 没有调用方时返回空字符串。
func CallerID(ctx context.Context) string {
	return incomingIdentityValue(ctx, IdentityCallerIDKey)
}

// Requester 返回当前请求者及其客户端的只读副本，可直接用于审计。
// 上下文没有有效请求者时返回系统。
func Requester(ctx context.Context) *commonv1.Requester {
	raw := incomingIdentityValue(ctx, IdentityRequesterKey)
	if raw != "" {
		var requester commonv1.Requester
		if err := proto.Unmarshal([]byte(raw), &requester); err == nil &&
			requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_UNSPECIFIED {
			return &requester
		}
	}
	return &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}
}

// OutgoingIdentityContext 将当前上下文中的请求者句柄附加到出站 gRPC metadata。
// 如果调用方已经在出站 metadata 中显式写入了句柄键，则保持原值由内核校验。
func OutgoingIdentityContext(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	if outMD, ok := metadata.FromOutgoingContext(ctx); ok && len(outMD.Get(IdentityRequesterHandleKey)) > 0 {
		return ctx
	}
	if handle := incomingIdentityValue(ctx, IdentityRequesterHandleKey); handle != "" {
		return metadata.AppendToOutgoingContext(ctx, IdentityRequesterHandleKey, handle)
	}
	return ctx
}

// UnaryClientIdentityInterceptor 为一元 gRPC 客户端调用自动传递请求者句柄。
func UnaryClientIdentityInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return invoker(OutgoingIdentityContext(ctx), method, req, reply, cc, opts...)
	}
}

// StreamClientIdentityInterceptor 为流式 gRPC 客户端调用自动传递请求者句柄。
func StreamClientIdentityInterceptor() grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		return streamer(OutgoingIdentityContext(ctx), desc, cc, method, opts...)
	}
}

func incomingIdentityValue(ctx context.Context, key string) string {
	if ctx == nil {
		return ""
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	values := md.Get(key)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}
