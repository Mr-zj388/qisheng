package kernel

import (
	"context"
	"fmt"
	"slices"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type kernelServices struct {
	kernelv1.UnimplementedKernelServiceServer
	kernelv1.UnimplementedPluginServiceServer
	kernelv1.UnimplementedPluginControlServiceServer
	lifecycle  *lifecycle
	instanceID uint64
}

func (k *lifecycle) registerKernelServices(ctx context.Context) (func() error, error) {
	provides := map[string]serviceProvision{
		kernelv1.PluginService_ServiceDesc.ServiceName:        {},
		kernelv1.KernelService_ServiceDesc.ServiceName:        {},
		kernelv1.PluginControlService_ServiceDesc.ServiceName: {},
	}
	ctx, cancel := context.WithCancel(ctx)
	host := k.newPluginHost(ctx, kernelID, pluginDeclarations{provides: provides})
	handler := &kernelServices{lifecycle: k, instanceID: host.instanceID}
	kernelv1.RegisterPluginServiceServer(host, handler)
	kernelv1.RegisterPluginControlServiceServer(host, handler)
	kernelv1.RegisterKernelServiceServer(host, handler)
	if err := host.publish(host.channel); err != nil {
		cancel()
		return nil, fmt.Errorf("注册内核服务: %w", err)
	}
	return func() error {
		k.services.remove(host)
		cancel()
		return host.stop()
	}, nil
}

func (s *kernelServices) GetReadiness(context.Context, *kernelv1.GetReadinessRequest) (*kernelv1.GetReadinessResponse, error) {
	k := s.lifecycle
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, p := range k.plugins {
		if p.critical && p.state != kernelv1.PluginState_PLUGIN_STATE_RUNNING {
			return &kernelv1.GetReadinessResponse{}, nil
		}
	}
	return &kernelv1.GetReadinessResponse{Ready: true}, nil
}

func (s *kernelServices) StopKernel(ctx context.Context, _ *kernelv1.StopKernelRequest) (*kernelv1.StopKernelResponse, error) {
	// RPC 结束后再关停，以免取消调用方的实例上下文时中断确认响应。
	context.AfterFunc(ctx, func() { s.lifecycle.cancel(errStopKernel) })
	return &kernelv1.StopKernelResponse{}, nil
}

func (s *kernelServices) ListPlugins(context.Context, *kernelv1.ListPluginsRequest) (*kernelv1.ListPluginsResponse, error) {
	return s.lifecycle.pluginSnapshot(), nil
}

func (k *lifecycle) pluginSnapshot() *kernelv1.ListPluginsResponse {
	k.mu.Lock()
	defer k.mu.Unlock()
	response := &kernelv1.ListPluginsResponse{
		Plugins:      make([]*kernelv1.PluginStatus, 0, len(k.plugins)),
		LastSequence: uint64(len(k.changes)), KernelStartedAt: k.startedAt,
	}
	for _, p := range k.plugins {
		var restarts uint32
		if p.starts > 0 {
			restarts = p.starts - 1
		}
		response.Plugins = append(response.Plugins, &kernelv1.PluginStatus{
			Manifest: p.manifest, State: p.state, Dependencies: p.dependencies, StateChanges: slices.Clone(p.history),
			ExecutionMode: p.executionMode, Protected: p.isProtected(), Critical: p.critical, Pid: p.pid, RestartCount: restarts,
		})
	}
	return response
}

func (s *kernelServices) GetPluginManifest(_ context.Context, req *kernelv1.GetPluginManifestRequest) (*kernelv1.GetPluginManifestResponse, error) {
	// 插件集合及其清单在注册内核服务前已固定。
	if p := s.lifecycle.byID[req.GetPluginId()]; p != nil {
		return &kernelv1.GetPluginManifestResponse{Manifest: p.manifest}, nil
	}
	return nil, status.Error(codes.NotFound, "当前组合中没有该插件")
}

func (s *kernelServices) WatchPluginStates(req *kernelv1.WatchPluginStatesRequest, stream kernelv1.PluginService_WatchPluginStatesServer) error {
	k := s.lifecycle
	next := req.GetAfterSequence()
	k.mu.Lock()
	if next > uint64(len(k.changes)) {
		k.mu.Unlock()
		return status.Error(codes.InvalidArgument, "状态变化序号超过本次内核运行的最新记录")
	}
	for {
		if next == uint64(len(k.changes)) {
			changed := k.changed
			k.mu.Unlock()
			select {
			case <-stream.Context().Done():
				return stream.Context().Err()
			case <-changed:
			}
		} else {
			change := k.changes[next]
			k.mu.Unlock()
			if err := stream.Send(&kernelv1.WatchPluginStatesResponse{Change: change}); err != nil {
				return err
			}
			next++
		}
		k.mu.Lock()
	}
}
