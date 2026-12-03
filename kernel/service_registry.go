package kernel

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sync"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/kernel/internal/rpccontext"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/fullstorydev/grpchan/inprocgrpc"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
)

var pluginIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]{1,31}$`)

type serviceRegistry struct {
	identity  rpccontext.Scope
	mu        sync.RWMutex
	providers map[string]map[string]serviceProvider
}

type serviceProvider struct {
	ctx     context.Context
	channel *inprocgrpc.Channel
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

type serviceDeclarations struct {
	provides        map[string]bool
	dependencies    map[string]struct{}
	canSetRequester bool
}

func (k *lifecycle) newPluginHost(ctx context.Context, id string, declarations serviceDeclarations) *pluginHost {
	h := &pluginHost{
		id: id, ctx: ctx, logger: k.logger.With("plugin_id", id), services: k.services,
		canSetRequester: declarations.canSetRequester,
		provides:        maps.Clone(declarations.provides), dependencies: declarations.dependencies,
	}
	h.channel = h.newChannel()
	return h
}

func validateServiceDeclarations(manifest *kernelv1.Manifest) (serviceDeclarations, error) {
	provides := make(map[string]bool, len(manifest.GetProvides()))
	dependencies := make(map[string]struct{}, len(manifest.GetDependencies()))
	for _, provision := range manifest.GetProvides() {
		name := provision.GetServiceName()
		if serviceDescriptor(name) == nil {
			return serviceDeclarations{}, fmt.Errorf("提供的服务 %q 没有对应的 Protobuf 服务契约", name)
		}
		if _, exists := provides[name]; exists {
			return serviceDeclarations{}, fmt.Errorf("重复声明提供服务 %q", name)
		}
		provides[name] = false
	}
	for _, dependency := range manifest.GetDependencies() {
		name := dependency.GetServiceName()
		if !protoreflect.FullName(name).IsValid() {
			return serviceDeclarations{}, fmt.Errorf("依赖的服务名 %q 无效", name)
		}
		if _, exists := dependencies[name]; exists {
			return serviceDeclarations{}, fmt.Errorf("重复声明依赖服务 %q", name)
		}
		dependencies[name] = struct{}{}
	}
	return serviceDeclarations{
		provides: provides, dependencies: dependencies,
		canSetRequester: manifest.GetPermissions().GetSetRequester(),
	}, nil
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
	registered, declared := h.provides[name]
	if !declared {
		h.registerErr = fmt.Errorf("注册了清单未声明的服务 %q", name)
		return
	}
	if registered {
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
	h.provides[name] = true
}

func (h *pluginHost) publish() error {
	h.registerMu.Lock()
	defer h.registerMu.Unlock()
	h.sealed = true
	if h.registerErr != nil {
		return h.registerErr
	}
	for _, name := range slices.Sorted(maps.Keys(h.provides)) {
		if !h.provides[name] {
			return fmt.Errorf("清单声明了服务 %q，但启动时未注册", name)
		}
	}
	h.services.mu.Lock()
	defer h.services.mu.Unlock()
	for name := range h.provides {
		if h.services.providers[name] == nil {
			h.services.providers[name] = make(map[string]serviceProvider)
		}
		h.services.providers[name][h.id] = serviceProvider{ctx: h.ctx, channel: h.channel}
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
	if _, ok := h.dependencies[serviceName]; !ok {
		return nil, undeclaredDependency(serviceName)
	}
	if isExtensionPoint(serviceName) {
		return nil, wrongServiceKind(serviceName, "扩展点", "Providers")
	}
	return &serviceConn{
		services: h.services, callerCtx: h.ctx, callerID: h.id, serviceName: serviceName,
	}, nil
}

func (h *pluginHost) Providers(serviceName string) ([]sdk.Provider, error) {
	if _, ok := h.dependencies[serviceName]; !ok {
		return nil, undeclaredDependency(serviceName)
	}
	if !isExtensionPoint(serviceName) {
		return nil, wrongServiceKind(serviceName, "普通服务", "Dependency")
	}
	h.services.mu.RLock()
	ids := slices.Sorted(maps.Keys(h.services.providers[serviceName]))
	h.services.mu.RUnlock()
	providers := make([]sdk.Provider, 0, len(ids))
	for _, id := range ids {
		providers = append(providers, sdk.Provider{
			PluginID: id,
			Conn: &serviceConn{
				services: h.services, callerCtx: h.ctx, callerID: h.id,
				serviceName: serviceName, providerID: id,
			},
		})
	}
	return providers, nil
}
