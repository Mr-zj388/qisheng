package sdk

import (
	"context"
	"log/slog"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// Plugin 提供内置插件的清单与实例启动入口。
type Plugin interface {
	Manifest() *kernelv1.Manifest
	// Start 返回 nil 表示启动成功。ctx 在启动超时或实例卸载时取消。
	// 插件应响应取消并尽快返回，内核随后执行已登记的清理。
	// 重启时会用新的上下文和宿主再次调用 Start。
	Start(ctx context.Context, host Host) error
}

// Host 提供插件实例可用的宿主能力。
type Host interface {
	// RegisterService 在 Start 中登记清单已声明的服务。可直接传给生成的注册函数。
	// 登记错误由内核统一在 Start 完成后报告。服务在 Start 成功后才对外可用。
	grpc.ServiceRegistrar
	// Dependency 返回绑定到已声明的普通服务的连接，每次调用时解析当前提供方。
	// 插件服务连接只接受内核认可的 gRPC 调用选项，禁止使用逐 RPC 凭据注入 metadata。
	Dependency(serviceName string) (grpc.ClientConnInterface, error)
	// Providers 返回已声明的扩展点当前可用的提供方，按插件 ID 排序。
	Providers(serviceName string) ([]Provider, error)
	// Publish 广播已声明主题的 Protobuf 消息，返回后可以复用原消息。
	Publish(topic string, message proto.Message) error
	// Subscribe 为已声明主题创建独立队列，实例卸载时自动结束。
	Subscribe(topic string) (EventSubscription, error)
	// WithRequester 向内核登记请求者并派生带句柄的上下文，供后续调用使用。
	// 当 ctx 结束或插件实例停止时，内核回收该登记。
	// 清单未声明权限或请求者无效时记录警告并返回原上下文。
	WithRequester(ctx context.Context, requester *commonv1.Requester) context.Context
	// RetainRequester 显式保留当前上下文中的请求者，用于在超出入站调用生命周期的任务中继续代表原请求者调用其他插件。
	// 首次保留按 ttl 确定任务截止时间；基于已保留句柄或其下游句柄再次保留时不会延长原任务期限。
	// 返回带长期句柄的派生上下文（不受入站取消影响）和释放函数；释放、到期或插件实例停止时内核回收句柄。
	RetainRequester(ctx context.Context, ttl time.Duration) (context.Context, func())
	// Config 在 Start 中将本插件已校验的配置快照解码到 dst 指向的值。
	Config(dst any) error
	// Logger 返回带插件 ID 的日志器，可在后台任务中使用。
	Logger() *slog.Logger
	// Go 由 Start 顺序调用，启动使用实例上下文的任务并登记等待。
	// panic 或返回错误会使插件失败。任务应在实例上下文取消后尽快退出。
	Go(task func(context.Context) error)
	// Defer 由 Start 顺序调用。实例上下文取消后，清理与等待按登记的逆序执行。
	Defer(cleanup func() error)
}

// Provider 是扩展点的一个提供方。Conn 绑定到该插件和该扩展点。
type Provider struct {
	PluginID string
	Conn     grpc.ClientConnInterface
	// Hook 是钩子处理方的有效策略，普通扩展点使用零值。
	Hook HookPolicy
}
