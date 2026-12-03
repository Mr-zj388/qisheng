package sdk

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

// HookPolicy 是内核校验后的处理顺序、失败策略与超时。
type HookPolicy struct {
	Order         int32
	FailurePolicy kernelv1.HookFailurePolicy
	Timeout       time.Duration
}

// HookResult 包含当前状态。BlockReason 非空时表示拦下。
type HookResult[T any] struct {
	State       T
	BlockReason string
}

// RunHooks 经宿主取得已声明钩子点的处理方，依次调用，遇到拦截即返回。
// invoke 使用传入的上下文调用钩子契约，将允许的改写与补充上下文应用到新状态。
// invoke 应把输入状态视为只读，放行且没有改写时返回原状态。
// 查找处理方或整个调用被取消时返回错误，单个处理方的错误按其失败策略处理。
func RunHooks[T any](
	ctx context.Context, host Host, serviceName string, initial T,
	invoke func(context.Context, grpc.ClientConnInterface, T) (HookResult[T], error),
) (HookResult[T], error) {
	providers, err := host.Providers(serviceName)
	if err != nil {
		return HookResult[T]{}, err
	}
	descriptor, _ := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(serviceName))
	service, ok := descriptor.(protoreflect.ServiceDescriptor)
	if !ok || proto.GetExtension(service.Options(), kernelv1.E_Hook) != true {
		return HookResult[T]{}, status.Errorf(codes.FailedPrecondition, "服务 %q 不是钩子点", serviceName)
	}
	slices.SortFunc(providers, func(a, b Provider) int {
		return cmp.Or(cmp.Compare(a.Hook.Order, b.Hook.Order), cmp.Compare(a.PluginID, b.PluginID))
	})

	current := HookResult[T]{State: initial}
	for _, provider := range providers {
		if err := ctx.Err(); err != nil {
			return HookResult[T]{}, err
		}
		callCtx, cancel := context.WithTimeout(ctx, provider.Hook.Timeout)
		next, err := invoke(callCtx, provider.Conn, current.State)
		deadlineErr := callCtx.Err()
		cancel()
		if err := ctx.Err(); err != nil {
			return HookResult[T]{}, err
		}
		if deadlineErr != nil {
			err = status.FromContextError(deadlineErr).Err()
		}
		if err != nil {
			code := status.Code(err)
			host.Logger().WarnContext(ctx, "钩子处理方调用失败",
				"service", serviceName, "provider_id", provider.PluginID, "grpc_code", code.String())
			if provider.Hook.FailurePolicy == kernelv1.HookFailurePolicy_HOOK_FAILURE_POLICY_BLOCK {
				current.BlockReason = fmt.Sprintf("钩子处理方 %q 调用失败（%s）", provider.PluginID, code)
				return current, nil
			}
			continue
		}
		if next.BlockReason != "" {
			current.BlockReason = next.BlockReason
			return current, nil
		}
		current = next
	}
	if err := ctx.Err(); err != nil {
		return HookResult[T]{}, err
	}
	return current, nil
}
