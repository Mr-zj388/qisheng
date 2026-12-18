package kernel

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

const maxDeclarationBytes = 64 << 10

var pluginIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}$`)

type serviceRegistry struct {
	requesters     *requesterStore
	nextInstanceID atomic.Uint64
	mu             sync.RWMutex
	providers      map[string]map[string]serviceProvider
}

type serviceProvider struct {
	host    *pluginHost
	channel grpc.ClientConnInterface
	hook    sdk.HookPolicy
}

func validatePluginID(id string) error {
	if !pluginIDPattern.MatchString(id) {
		return fmt.Errorf("插件 ID 必须以小写字母开头，由 2–32 个小写字母或数字组成")
	}
	switch id {
	case "api", "plugins", "settings", "healthz", "readyz", "assets", "login", kernelID:
		return fmt.Errorf("插件 ID %q 为保留名称", id)
	}
	return nil
}

type pluginDeclarations struct {
	provides        map[string]serviceProvision
	dependencies    map[string]struct{}
	canSetRequester bool
	events          eventDeclarations
}

type serviceProvision struct {
	registered bool
	hook       sdk.HookPolicy
}

func (k *lifecycle) newPluginHost(ctx context.Context, id string, declarations pluginDeclarations) *pluginHost {
	h := &pluginHost{
		id: id, instanceID: k.services.nextInstanceID.Add(1), ctx: ctx, logger: k.logger.With("plugin_id", id), services: k.services,
		canSetRequester: declarations.canSetRequester,
		provides:        maps.Clone(declarations.provides), dependencies: declarations.dependencies,
		eventBroker: &k.broadcast, eventDeclarations: declarations.events,
	}
	h.channel = h.newChannel()
	return h
}

func isReservedPlatformService(name string) bool {
	return strings.HasPrefix(name, "plugin.") || strings.HasPrefix(name, "grpc.") ||
		name == kernelv1.PluginRuntimeService_ServiceDesc.ServiceName || name == kernelv1.HostBridgeService_ServiceDesc.ServiceName
}

func validatePluginDeclarations(manifest *kernelv1.Manifest) (pluginDeclarations, error) {
	provides := make(map[string]serviceProvision, len(manifest.GetProvides()))
	dependencies := make(map[string]struct{}, len(manifest.GetDependencies()))
	for _, provision := range manifest.GetProvides() {
		name := provision.GetServiceName()
		if isReservedPlatformService(name) {
			return pluginDeclarations{}, fmt.Errorf("服务 %q 由插件平台保留", name)
		}
		service := serviceDescriptor(name)
		if service == nil {
			return pluginDeclarations{}, fmt.Errorf("提供的服务 %q 没有对应的 Protobuf 服务契约", name)
		}
		if _, exists := provides[name]; exists {
			return pluginDeclarations{}, fmt.Errorf("重复声明提供服务 %q", name)
		}
		if size := proto.Size(provision.GetDeclaration()); size > maxDeclarationBytes {
			return pluginDeclarations{}, fmt.Errorf("服务 %q 的 declaration 编码为 %d 字节，超过 %d 字节上限", name, size, maxDeclarationBytes)
		}
		hook, err := validateHookPolicy(service, provision)
		if err != nil {
			return pluginDeclarations{}, fmt.Errorf("提供的服务 %q: %w", name, err)
		}
		provides[name] = serviceProvision{hook: hook}
	}
	for _, dependency := range manifest.GetDependencies() {
		name := dependency.GetServiceName()
		if isReservedPlatformService(name) {
			return pluginDeclarations{}, fmt.Errorf("服务 %q 由插件平台保留", name)
		}
		if !protoreflect.FullName(name).IsValid() {
			return pluginDeclarations{}, fmt.Errorf("依赖的服务名 %q 无效", name)
		}
		if _, exists := dependencies[name]; exists {
			return pluginDeclarations{}, fmt.Errorf("重复声明依赖服务 %q", name)
		}
		dependencies[name] = struct{}{}
	}
	events, err := validateEventDeclarations(manifest)
	if err != nil {
		return pluginDeclarations{}, err
	}
	return pluginDeclarations{
		provides: provides, dependencies: dependencies,
		canSetRequester: manifest.GetPermissions().GetSetRequester(), events: events,
	}, nil
}

func validateHookPolicy(service protoreflect.ServiceDescriptor, provision *kernelv1.ServiceProvision) (sdk.HookPolicy, error) {
	policy := provision.GetFailurePolicy()
	if proto.GetExtension(service.Options(), kernelv1.E_Hook) != true {
		if provision.GetOrder() != 0 || policy != 0 || provision.TimeoutMs != nil {
			return sdk.HookPolicy{}, fmt.Errorf("只有钩子点可以设置钩子策略")
		}
		return sdk.HookPolicy{}, nil
	}
	if proto.GetExtension(service.Options(), kernelv1.E_ExtensionPoint) != true {
		return sdk.HookPolicy{}, fmt.Errorf("钩子点必须标为扩展点")
	}
	switch policy {
	case kernelv1.HookFailurePolicy_HOOK_FAILURE_POLICY_UNSPECIFIED:
		policy = kernelv1.HookFailurePolicy_HOOK_FAILURE_POLICY_CONTINUE
	case kernelv1.HookFailurePolicy_HOOK_FAILURE_POLICY_CONTINUE, kernelv1.HookFailurePolicy_HOOK_FAILURE_POLICY_BLOCK:
	default:
		return sdk.HookPolicy{}, fmt.Errorf("无效的钩子失败策略 %d", policy)
	}
	const defaultTimeout, maximumTimeout = 5 * time.Second, 60 * time.Second
	timeout := defaultTimeout
	if provision.TimeoutMs != nil {
		timeout = time.Duration(provision.GetTimeoutMs()) * time.Millisecond
		if timeout <= 0 || timeout > maximumTimeout {
			return sdk.HookPolicy{}, fmt.Errorf("钩子 timeout_ms 必须在 1 到 %d 之间", maximumTimeout.Milliseconds())
		}
	}
	return sdk.HookPolicy{Order: provision.GetOrder(), FailurePolicy: policy, Timeout: timeout}, nil
}

func serviceDescriptor(name string) protoreflect.ServiceDescriptor {
	descriptor, _ := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(name))
	service, _ := descriptor.(protoreflect.ServiceDescriptor)
	return service
}

func isExtensionPoint(name string) bool {
	service := serviceDescriptor(name)
	return service != nil && proto.GetExtension(service.Options(), kernelv1.E_ExtensionPoint) == true
}

func (h *pluginHost) RegisterService(desc *grpc.ServiceDesc, implementation any) {
	h.registerMu.Lock()
	defer h.registerMu.Unlock()
	if h.sealed || h.ctx.Err() != nil {
		h.logger.Warn("服务只能在插件启动期间注册")
		return
	}
	if h.registerErr != nil {
		return
	}
	if desc == nil {
		h.registerErr = fmt.Errorf("服务描述不能为空")
		return
	}
	name := desc.ServiceName
	provision, declared := h.provides[name]
	if !declared {
		h.registerErr = fmt.Errorf("注册了清单未声明的服务 %q", name)
		return
	}
	if provision.registered {
		h.registerErr = fmt.Errorf("重复注册服务 %q", name)
		return
	}
	// grpc.ServiceRegistrar 没有错误返回，grpchan 拒绝无效实现时会 panic。
	defer func() {
		if recovered := recover(); recovered != nil {
			h.registerErr = fmt.Errorf("注册服务 %q 失败: %v", name, recovered)
		}
	}()
	h.channel.RegisterService(desc, implementation)
	provision.registered = true
	h.provides[name] = provision
}

func (h *pluginHost) sealRegistration() error {
	h.registerMu.Lock()
	defer h.registerMu.Unlock()
	h.sealed = true
	if h.registerErr != nil {
		return h.registerErr
	}
	for _, name := range slices.Sorted(maps.Keys(h.provides)) {
		if !h.provides[name].registered {
			return fmt.Errorf("清单声明了服务 %q，但启动时未注册", name)
		}
	}
	return nil
}

func (h *pluginHost) publish(channel grpc.ClientConnInterface) error {
	if channel == h.channel {
		if err := h.sealRegistration(); err != nil {
			return err
		}
	}
	h.services.mu.Lock()
	defer h.services.mu.Unlock()
	for name, provision := range h.provides {
		if h.services.providers[name] == nil {
			h.services.providers[name] = make(map[string]serviceProvider)
		}
		h.services.providers[name][h.id] = serviceProvider{host: h, channel: channel, hook: provision.hook}
	}
	return nil
}

func (r *serviceRegistry) remove(h *pluginHost) {
	h.registerMu.Lock()
	defer h.registerMu.Unlock()
	h.sealed = true
	r.mu.Lock()
	defer r.mu.Unlock()
	for name := range h.provides {
		delete(r.providers[name], h.id)
		if len(r.providers[name]) == 0 {
			delete(r.providers, name)
		}
	}
}

func (h *pluginHost) Dependency(serviceName string) (grpc.ClientConnInterface, error) {
	if err := h.checkDependency(serviceName); err != nil {
		return nil, err
	}
	return &serviceConn{
		services: h.services, caller: h, serviceName: serviceName,
	}, nil
}

func (h *pluginHost) checkDependency(serviceName string) error {
	if _, ok := h.dependencies[serviceName]; !ok {
		return undeclaredDependency(serviceName)
	}
	if isExtensionPoint(serviceName) {
		return wrongServiceKind(serviceName, "扩展点", "Providers")
	}
	return nil
}

func (h *pluginHost) checkProviders(serviceName string) error {
	if _, ok := h.dependencies[serviceName]; !ok {
		return undeclaredDependency(serviceName)
	}
	if !isExtensionPoint(serviceName) {
		return wrongServiceKind(serviceName, "普通服务", "Dependency")
	}
	return nil
}

func (h *pluginHost) Providers(serviceName string) ([]sdk.Provider, error) {
	if err := h.checkProviders(serviceName); err != nil {
		return nil, err
	}
	h.services.mu.RLock()
	defer h.services.mu.RUnlock()
	available := h.services.providers[serviceName]
	providers := make([]sdk.Provider, 0, len(available))
	for _, id := range slices.Sorted(maps.Keys(available)) {
		providers = append(providers, sdk.Provider{
			PluginID: id,
			Hook:     available[id].hook,
			Conn: &serviceConn{
				services: h.services, caller: h,
				serviceName: serviceName, providerID: id,
			},
		})
	}
	return providers, nil
}
