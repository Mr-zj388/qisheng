// Package rpccontext 保存由内核写入的调用方和请求者。
package rpccontext

import (
	"context"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	"google.golang.org/protobuf/proto"
)

type identityKey struct{}

type identity struct {
	scope     *Scope
	callerID  string
	requester *commonv1.Requester
}

// Scope 将可信身份绑定到签发它的内核实例。
// 保持非零大小，使不同内核的地址始终可区分。
type Scope struct{ _ byte }

func (s *Scope) WithRequester(ctx context.Context, requester *commonv1.Requester) context.Context {
	value := s.read(ctx)
	value.requester = proto.CloneOf(requester)
	return context.WithValue(ctx, identityKey{}, value)
}

func (s *Scope) WithCaller(ctx context.Context, callerID string) context.Context {
	value := s.read(ctx)
	value.callerID = callerID
	return context.WithValue(ctx, identityKey{}, value)
}

func (s *Scope) Transfer(ctx, clientCtx context.Context) context.Context {
	return context.WithValue(ctx, identityKey{}, s.read(clientCtx))
}

func (s *Scope) read(ctx context.Context) identity {
	if value := fromContext(ctx); value.scope == s {
		return value
	}
	return identity{scope: s}
}

func fromContext(ctx context.Context) identity {
	if ctx == nil {
		return identity{}
	}
	value, _ := ctx.Value(identityKey{}).(identity)
	return value
}

func CallerID(ctx context.Context) string {
	return fromContext(ctx).callerID
}

func Requester(ctx context.Context) *commonv1.Requester {
	if requester := fromContext(ctx).requester; requester != nil {
		return proto.CloneOf(requester)
	}
	return &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}
}
