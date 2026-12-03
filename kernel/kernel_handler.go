package kernel

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type kernelServices struct {
	kernelv1.UnimplementedKernelServiceServer
	kernelv1.UnimplementedPluginServiceServer
	lifecycle *lifecycle
}

func (k *lifecycle) registerKernelServices(ctx context.Context, logger *slog.Logger) (func() error, error) {
	manifest := &kernelv1.Manifest{Id: kernelID, Provides: []*kernelv1.ServiceProvision{
		{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
		{ServiceName: kernelv1.KernelService_ServiceDesc.ServiceName},
	}}
	ctx, cancel := context.WithCancel(ctx)
	host, err := newPluginHost(ctx, logger, k.services, manifest)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("创建内核服务宿主: %w", err)
	}
	handler := &kernelServices{lifecycle: k}
	kernelv1.RegisterPluginServiceServer(host, handler)
	kernelv1.RegisterKernelServiceServer(host, handler)
	if err := host.publish(); err != nil {
		cancel()
		return nil, fmt.Errorf("注册内核服务: %w", err)
	}
	return func() error {
		k.services.remove(host)
		cancel()
		return host.stop()
	}, nil
}

func (s *kernelServices) StopKernel(ctx context.Context, _ *kernelv1.StopKernelRequest) (*kernelv1.StopKernelResponse, error) {
	// RPC 结束后再关停，以免取消调用方的实例上下文时中断确认响应。
	context.AfterFunc(ctx, func() { s.lifecycle.cancel(errStopKernel) })
	return &kernelv1.StopKernelResponse{}, nil
}

func (s *kernelServices) ListPlugins(context.Context, *kernelv1.ListPluginsRequest) (*kernelv1.ListPluginsResponse, error) {
	k := s.lifecycle
	k.mu.Lock()
	defer k.mu.Unlock()
	response := &kernelv1.ListPluginsResponse{
		Plugins:      make([]*kernelv1.PluginStatus, 0, len(k.plugins)),
		LastSequence: uint64(len(k.changes)),
	}
	for _, p := range k.plugins {
		response.Plugins = append(response.Plugins, &kernelv1.PluginStatus{
			Manifest: p.manifest, State: p.state, Dependencies: p.dependencies, StateChanges: slices.Clone(p.history),
		})
	}
	return response, nil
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
