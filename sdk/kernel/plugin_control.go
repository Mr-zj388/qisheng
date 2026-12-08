package kernel

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type controlOperation uint8

const (
	previewDisable controlOperation = iota
	disablePlugin
	enablePlugin
	restartPlugin
)

type controlRequest struct {
	ctx        context.Context
	instanceID uint64
	pluginID   string
	operation  controlOperation
	result     chan controlResult
}

type controlResult struct {
	affected []string
	err      error
}

func (s *kernelServices) PreviewDisablePlugin(ctx context.Context, req *kernelv1.PreviewDisablePluginRequest) (*kernelv1.PreviewDisablePluginResponse, error) {
	result := s.control(ctx, req.GetPluginId(), previewDisable)
	return &kernelv1.PreviewDisablePluginResponse{AffectedPluginIds: result.affected}, result.err
}

func (s *kernelServices) DisablePlugin(ctx context.Context, req *kernelv1.DisablePluginRequest) (*kernelv1.DisablePluginResponse, error) {
	return &kernelv1.DisablePluginResponse{}, s.control(ctx, req.GetPluginId(), disablePlugin).err
}

func (s *kernelServices) EnablePlugin(ctx context.Context, req *kernelv1.EnablePluginRequest) (*kernelv1.EnablePluginResponse, error) {
	return &kernelv1.EnablePluginResponse{}, s.control(ctx, req.GetPluginId(), enablePlugin).err
}

func (s *kernelServices) RestartPlugin(ctx context.Context, req *kernelv1.RestartPluginRequest) (*kernelv1.RestartPluginResponse, error) {
	return &kernelv1.RestartPluginResponse{}, s.control(ctx, req.GetPluginId(), restartPlugin).err
}

func (s *kernelServices) control(ctx context.Context, id string, operation controlOperation) controlResult {
	k := s.lifecycle
	request := controlRequest{
		ctx: ctx, instanceID: s.instanceID, pluginID: id, operation: operation, result: make(chan controlResult, 1),
	}
	select {
	case k.controls <- request:
		select {
		case result := <-request.result:
			return result
		case <-ctx.Done():
		}
	case <-k.closed:
		return controlResult{err: status.Error(codes.Unavailable, "内核正在关停")}
	case <-ctx.Done():
	}
	return controlResult{err: ctx.Err()}
}

func (k *lifecycle) applyControl(ctx context.Context, request controlRequest) controlResult {
	if err := request.ctx.Err(); err != nil {
		return controlResult{err: err}
	}
	if err := ctx.Err(); err != nil {
		return controlResult{err: err}
	}
	if request.operation != previewDisable {
		// 等待监督循环期间入口请求可能已结束，执行写操作前查验权威句柄。
		requester, entry, ok := k.services.requesters.resolve(request.instanceID, incomingHandle(request.ctx))
		if !ok || entry.issuerID != "server" || requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
			return controlResult{err: errs.New("PLUGIN_CONTROL_USER_REQUIRED", http.StatusForbidden, codes.PermissionDenied,
				"插件控制需要经 server 认证的有效用户请求")}
		}
	}
	p := k.byID[request.pluginID]
	if p == nil {
		return controlResult{err: status.Error(codes.NotFound, "当前组合中没有该插件")}
	}
	switch request.operation {
	case previewDisable, disablePlugin:
		return k.disable(ctx, p, request.operation == previewDisable)
	case enablePlugin:
		if p.state != kernelv1.PluginState_PLUGIN_STATE_DISABLED {
			return controlResult{}
		}
		if p.config == nil {
			return controlResult{err: invalidPluginConfig()}
		}
		if err := k.storePluginEnabled(p.manifest.GetId(), true); err != nil {
			return controlResult{err: err}
		}
		p.failures, p.backoff, p.startReason = nil, 0, "用户启用了插件"
		k.transition(p, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, "用户启用了插件")
	case restartPlugin:
		if p.state != kernelv1.PluginState_PLUGIN_STATE_FAILED {
			return controlResult{err: errs.New("PLUGIN_NOT_FAILED", http.StatusConflict, codes.FailedPrecondition,
				"只有处于失败状态的插件可以手动重启")}
		}
		if p.config == nil {
			return controlResult{err: invalidPluginConfig()}
		}
		p.failures, p.backoff, p.startReason = nil, 0, "用户手动重启插件"
		k.transition(p, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, p.startReason)
		p.skipBackoff()
	}
	return controlResult{}
}

func (k *lifecycle) disable(ctx context.Context, p *pluginInstance, preview bool) controlResult {
	id := p.manifest.GetId()
	if p.isProtected() {
		return controlResult{err: errs.New("PLUGIN_PROTECTED", http.StatusConflict, codes.FailedPrecondition,
			fmt.Sprintf("插件 %q 受保护，不能停用", id))}
	}
	if p.state == kernelv1.PluginState_PLUGIN_STATE_DISABLED {
		return controlResult{}
	}
	dependents := k.requiredDependents(p)
	for _, downstream := range dependents {
		if downstream.isProtected() {
			return controlResult{err: errs.New("PLUGIN_PROTECTED", http.StatusConflict, codes.FailedPrecondition,
				fmt.Sprintf("停用插件 %q 会使受保护插件 %q 缺少必需依赖", id, downstream.manifest.GetId()))}
		}
	}
	if preview {
		var affected []string
		for _, downstream := range dependents {
			if downstream.state != kernelv1.PluginState_PLUGIN_STATE_DISABLED {
				affected = append(affected, downstream.manifest.GetId())
			}
		}
		return controlResult{affected: affected}
	}
	if err := k.storePluginEnabled(id, false); err != nil {
		return controlResult{err: err}
	}
	reason := fmt.Sprintf("必需依赖的插件 %s 已停用", id)
	for _, downstream := range dependents {
		switch downstream.state {
		case kernelv1.PluginState_PLUGIN_STATE_RUNNING, kernelv1.PluginState_PLUGIN_STATE_LOADING:
			k.unload(ctx, downstream, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, reason)
		case kernelv1.PluginState_PLUGIN_STATE_FAILED:
			if downstream.startReason != "" {
				downstream.startReason = "必需依赖已恢复，重新启动"
				k.transition(downstream, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, reason)
				downstream.skipBackoff()
			}
		}
	}
	p.startReason = ""
	k.unload(ctx, p, kernelv1.PluginState_PLUGIN_STATE_DISABLED, "用户停用了插件")
	p.skipBackoff()
	return controlResult{}
}

func invalidPluginConfig() error {
	return errs.New("PLUGIN_CONFIG_INVALID", http.StatusConflict, codes.FailedPrecondition, "插件配置无效，请修正配置后重启内核")
}
