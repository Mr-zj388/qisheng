package kernel

import (
	"context"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var secretNamePrefixPattern = regexp.MustCompile(`^[a-z0-9/_-]+$`)

func (k *lifecycle) prepare(ctx context.Context, plugins []sdk.Plugin, options Options) (func() error, error) {
	byID := make(map[string]*pluginInstance, len(plugins))
	providers := map[string][]string{
		kernelv1.KernelService_ServiceDesc.ServiceName:        {kernelID},
		kernelv1.PluginService_ServiceDesc.ServiceName:        {kernelID},
		kernelv1.PluginControlService_ServiceDesc.ServiceName: {kernelID},
	}
	for _, plugin := range plugins {
		manifest := proto.CloneOf(plugin.Manifest())
		id := manifest.GetId()
		if _, exists := byID[id]; exists {
			return nil, fmt.Errorf("插件 ID %q 重复", id)
		}
		p, err := newPluginInstance(plugin, manifest)
		if err != nil {
			return nil, fmt.Errorf("插件 %q 的清单无效: %w", id, err)
		}
		if command, ok := options.OutOfProcess[id]; ok {
			if command.Path == "" {
				return nil, fmt.Errorf("进程外插件 %q 缺少启动命令", id)
			}
			p.process = ProcessCommand{Path: command.Path, Args: slices.Clone(command.Args), Env: slices.Clone(command.Env)}
			p.executionMode = kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS
		}
		byID[id] = p
		k.plugins = append(k.plugins, p)
		for _, provision := range manifest.GetProvides() {
			name := provision.GetServiceName()
			if other := providers[name]; len(other) > 0 && !isExtensionPoint(name) {
				return nil, fmt.Errorf("普通服务 %q 由插件 %q 和 %q 重复提供", name, other[0], id)
			}
			providers[name] = append(providers[name], id)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(options.OutOfProcess)) {
		if byID[id] == nil {
			return nil, fmt.Errorf("进程外插件 %q 不在当前组合中", id)
		}
	}
	k.byID = byID
	for _, id := range options.CriticalPluginIDs {
		p := byID[id]
		if p == nil {
			return nil, fmt.Errorf("关键插件 %q 不在当前组合中", id)
		}
		p.critical = true
	}
	for _, id := range options.StopOnRuntimeFailurePluginIDs {
		p := byID[id]
		if p == nil {
			return nil, fmt.Errorf("启用运行故障关停的插件 %q 不在当前组合中", id)
		}
		p.stopOnRuntimeFailure = true
	}
	for _, ids := range providers {
		slices.Sort(ids)
	}
	for _, p := range k.plugins {
		for _, dep := range p.manifest.GetDependencies() {
			name := dep.GetServiceName()
			extension := isExtensionPoint(name)
			p.dependencies = append(p.dependencies, &kernelv1.PluginDependency{
				ServiceName: name, Optional: dep.GetOptional() || extension,
				ExtensionPoint: extension, ProviderPluginIds: providers[name],
			})
		}
	}
	order, err := dependencyStopOrder(k.plugins, byID)
	if err != nil {
		return nil, err
	}
	k.stopOrder = order
	if err := k.loadPluginState(options.DataDir); err != nil {
		return nil, err
	}
	if err := k.configure(byID, options); err != nil {
		return nil, err
	}
	if size := k.startupSnapshotSizeBound(); size > maxMessageBytes {
		return nil, fmt.Errorf("插件组合正常启动后 ListPlugins 快照编码上界为 %d 字节，超过 %d 字节上限", size, maxMessageBytes)
	}
	return k.registerKernelServices(ctx)
}

func (k *lifecycle) startupSnapshotSizeBound() int {
	// 配置快照已含等待、停用或配置失败的记录及完整原因。正常首启不重启，
	// 每个等待中的插件至多新增加载、运行两条记录，序号按全局最大值计。
	list := k.pluginSnapshot()
	list.LastSequence += 2 * uint64(len(list.Plugins))
	// 负秒数和最大合法纳秒分别占用最长的 10 和 5 字节变长编码。
	maxEncodedTime := &timestamppb.Timestamp{Seconds: -1, Nanos: 999_999_999}
	for _, p := range list.Plugins {
		if p.State != kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES {
			continue
		}
		p.State = kernelv1.PluginState_PLUGIN_STATE_RUNNING
		if p.ExecutionMode == kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS {
			p.Pid = math.MaxUint32
		}
		p.StateChanges = append(p.StateChanges,
			&kernelv1.PluginStateChange{
				Sequence: list.LastSequence, PluginId: p.Manifest.GetId(), ChangedAt: maxEncodedTime,
				State: kernelv1.PluginState_PLUGIN_STATE_LOADING, Reason: initialLoadingReason,
			},
			&kernelv1.PluginStateChange{
				Sequence: list.LastSequence, PluginId: p.Manifest.GetId(), ChangedAt: maxEncodedTime,
				State: kernelv1.PluginState_PLUGIN_STATE_RUNNING, Reason: runningReason,
			},
		)
	}
	return proto.Size(list)
}

func newPluginInstance(plugin sdk.Plugin, manifest *kernelv1.Manifest) (*pluginInstance, error) {
	if err := validatePluginID(manifest.GetId()); err != nil {
		return nil, err
	}
	if err := validateWebManifest(manifest.GetId(), manifest.GetWeb()); err != nil {
		return nil, err
	}
	if err := validateSecretNamePrefixes(manifest.GetPermissions().GetSecretNamePrefixes()); err != nil {
		return nil, err
	}
	if err := validateControlTokenPathPrefixes(manifest.GetId(), manifest.GetHttp().GetControlTokenPathPrefixes()); err != nil {
		return nil, err
	}
	timeout := time.Duration(manifest.GetStartupTimeoutMs()) * time.Millisecond
	if timeout != 0 && (timeout < defaultStartupTimeout || timeout > maximumStartupTimeout) {
		return nil, fmt.Errorf("启动超时必须在 %s 到 %s 之间，0 使用默认值", defaultStartupTimeout, maximumStartupTimeout)
	}
	if timeout == 0 {
		timeout = defaultStartupTimeout
	}
	declarations, err := validatePluginDeclarations(manifest)
	if err != nil {
		return nil, err
	}
	executionMode := kernelv1.ExecutionMode_EXECUTION_MODE_IN_PROCESS
	if _, ok := plugin.(processPlugin); ok {
		executionMode = kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS
	}
	return &pluginInstance{plugin: plugin, manifest: manifest, declarations: declarations, timeout: timeout, executionMode: executionMode}, nil
}

func (p *pluginInstance) isProtected() bool {
	return p.critical || p.manifest.GetId() == "system"
}

func (k *lifecycle) requiredDependents(root *pluginInstance) []*pluginInstance {
	rootID := root.manifest.GetId()
	affected := map[string]bool{rootID: true}
	var dependents []*pluginInstance
	for _, p := range slices.Backward(k.stopOrder) {
		id := p.manifest.GetId()
		if id == rootID {
			continue
		}
		for _, dep := range p.dependencies {
			providers := dep.GetProviderPluginIds()
			if !dep.GetOptional() && len(providers) > 0 && affected[providers[0]] {
				affected[id] = true
				dependents = append(dependents, p)
				break
			}
		}
	}
	slices.Reverse(dependents)
	return dependents
}

func validateSecretNamePrefixes(prefixes []string) error {
	seen := make(map[string]bool, len(prefixes))
	for i, prefix := range prefixes {
		var reason string
		switch {
		case prefix == "":
			reason = "不能为空"
		case !strings.HasSuffix(prefix, "/"):
			reason = "必须以 / 结尾"
		case !secretNamePrefixPattern.MatchString(prefix):
			reason = "只允许小写字母、数字、-、_ 和 /"
		case seen[prefix]:
			reason = "在同一清单内重复"
		default:
			seen[prefix] = true
			continue
		}
		return fmt.Errorf("密钥名前缀 secret_name_prefixes[%d] %q %s", i, prefix, reason)
	}
	return nil
}

func validateControlTokenPathPrefixes(pluginID string, prefixes []string) error {
	namespace := "/api/" + pluginID + "/"
	seen := make(map[string]bool, len(prefixes))
	for i, prefix := range prefixes {
		var reason string
		switch {
		case prefix == "":
			reason = "不能为空"
		case !strings.HasSuffix(prefix, "/"):
			reason = "必须以 / 结尾"
		case path.Clean(prefix)+"/" != prefix:
			reason = "必须是规范路径"
		case !strings.HasPrefix(prefix, namespace):
			reason = "必须位于 " + namespace + " 下"
		case seen[prefix]:
			reason = "在同一清单内重复"
		default:
			seen[prefix] = true
			continue
		}
		return fmt.Errorf("控制令牌路径前缀 control_token_path_prefixes[%d] %q %s", i, prefix, reason)
	}
	return nil
}

// 普通服务的依赖决定卸载顺序。扩展点没有固定的提供方依赖。
func dependencyStopOrder(plugins []*pluginInstance, byID map[string]*pluginInstance) ([]*pluginInstance, error) {
	var order []*pluginInstance
	var path []string
	active := make(map[string]int, len(plugins))
	visited := make(map[string]bool, len(plugins))
	var visit func(*pluginInstance) error
	visit = func(p *pluginInstance) error {
		id := p.manifest.GetId()
		if start, ok := active[id]; ok {
			return fmt.Errorf("服务依赖成环: %s%s", strings.Join(path[start:], ""), id)
		}
		if visited[id] {
			return nil
		}
		active[id] = len(path)
		for _, dep := range p.dependencies {
			ids := dep.GetProviderPluginIds()
			if dep.GetExtensionPoint() || len(ids) == 0 || ids[0] == kernelID {
				continue
			}
			path = append(path, fmt.Sprintf("%s --[%s]--> ", id, dep.GetServiceName()))
			if err := visit(byID[ids[0]]); err != nil {
				return err
			}
			path = path[:len(path)-1]
		}
		delete(active, id)
		visited[id] = true
		order = append(order, p)
		return nil
	}
	for _, p := range plugins {
		if err := visit(p); err != nil {
			return nil, err
		}
	}
	slices.Reverse(order)
	return order, nil
}
