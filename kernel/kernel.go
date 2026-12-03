package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultStartupTimeout = 30 * time.Second
	maximumStartupTimeout = 5 * time.Minute
	shutdownTimeout       = 10 * time.Second
	kernelID              = "kernel"
)

var errStopKernel = errors.New("收到 StopKernel 请求")
var errShutdownTimeout = errors.New("插件卸载超时")

type lifecycle struct {
	services  *serviceRegistry
	plugins   []*pluginInstance
	stopOrder []*pluginInstance
	cancel    context.CancelCauseFunc
	started   chan error
	closed    chan struct{}
	err       error

	mu      sync.Mutex
	changes []*kernelv1.PluginStateChange
	changed chan struct{}
}

type pluginInstance struct {
	plugin       sdk.Plugin
	manifest     *kernelv1.Manifest
	host         *pluginHost
	cancel       context.CancelFunc
	timeout      time.Duration
	dependencies []*kernelv1.PluginDependency
	state        kernelv1.PluginState
	history      []*kernelv1.PluginStateChange
	startDone    chan struct{}
	stopDone     <-chan error
}

// Run 运行选定的插件，直到收到关停请求、上下文取消或启动出错。
func Run(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin) error {
	k, err := launch(ctx, logger, plugins)
	if err != nil {
		return err
	}
	<-k.closed
	return k.err
}

// Start 等待可启动的插件完成加载，返回可重复调用的关停函数。
// 上下文取消或收到 StopKernel 也会触发关停。
func Start(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin) (func() error, error) {
	k, err := launch(ctx, logger, plugins)
	if err != nil {
		return nil, err
	}
	if err := <-k.started; err != nil {
		<-k.closed
		return nil, k.err
	}
	return func() error {
		k.cancel(context.Canceled)
		<-k.closed
		return k.err
	}, nil
}

func launch(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin) (*lifecycle, error) {
	k := &lifecycle{
		services: &serviceRegistry{providers: make(map[string]map[string]serviceProvider)},
		started:  make(chan error, 1),
		closed:   make(chan struct{}),
		changed:  make(chan struct{}),
	}
	ctx, k.cancel = context.WithCancelCause(ctx)
	serviceHost, err := k.prepare(context.WithoutCancel(ctx), logger, plugins)
	if err != nil {
		k.cancel(err)
		for _, p := range k.plugins {
			p.cancel()
		}
		return nil, err
	}
	go func() {
		defer close(k.closed)
		defer k.cancel(context.Canceled)
		startErr := k.load(ctx)
		k.started <- startErr
		if startErr == nil {
			<-ctx.Done()
		}
		cause := context.Cause(ctx)
		reason := "内核正在关停"
		switch {
		case cause == errStopKernel:
			reason = cause.Error()
		case startErr != nil:
			reason = startErr.Error()
		}
		stopErr := k.stop(reason)
		if err := serviceHost(); err != nil {
			stopErr = errors.Join(stopErr, err)
		}
		if cause == errStopKernel && stopErr != nil {
			logger.Error("关停内核时清理失败", "error", stopErr)
			stopErr = nil
		}
		k.err = errors.Join(startErr, stopErr)
	}()
	return k, nil
}

type startupResult struct {
	plugin   *pluginInstance
	err      error
	timedOut bool
}

func (k *lifecycle) load(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan startupResult)
	var startErr error
	loading := 0
	for {
		for _, p := range k.plugins {
			if ctx.Err() != nil {
				break
			}
			if p.state != kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES || !k.dependenciesReady(p) {
				continue
			}
			k.transition(p, kernelv1.PluginState_PLUGIN_STATE_LOADING, "必需依赖已就绪")
			p.startDone = make(chan struct{})
			loading++
			go func() { results <- p.start(ctx) }()
		}
		if loading == 0 {
			return startErr
		}
		result := <-results
		loading--
		p := result.plugin
		if ctx.Err() != nil {
			continue
		}
		if result.err == nil {
			result.err = p.host.publish()
		}
		if result.err == nil {
			k.transition(p, kernelv1.PluginState_PLUGIN_STATE_RUNNING, "插件已启动")
			p.host.logger.Info("插件已启动")
			continue
		}
		k.transition(p, kernelv1.PluginState_PLUGIN_STATE_FAILED, result.err.Error())
		if result.timedOut {
			p.host.logger.Error("插件启动超时", "timeout", p.timeout)
			p.beginStop()
			continue
		}
		startErr = fmt.Errorf("启动插件 %s: %w", p.host.id, result.err)
		cancel()
	}
}

func (k *lifecycle) dependenciesReady(p *pluginInstance) bool {
	k.services.mu.RLock()
	defer k.services.mu.RUnlock()
	for _, dependency := range p.dependencies {
		if !dependency.GetOptional() && len(k.services.providers[dependency.GetServiceName()]) == 0 {
			return false
		}
	}
	return true
}

func (p *pluginInstance) start(ctx context.Context) startupResult {
	startCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		defer close(p.startDone)
		result <- p.plugin.Start(p.host.ctx, p.host)
	}()
	var err error
	select {
	case err = <-result:
	case <-startCtx.Done():
	}
	if errors.Is(startCtx.Err(), context.DeadlineExceeded) {
		return startupResult{plugin: p, err: fmt.Errorf("插件启动超时（%s）", p.timeout), timedOut: true}
	}
	return startupResult{plugin: p, err: err}
}

func (k *lifecycle) stop(reason string) error {
	var stopErr error
	for _, p := range k.stopOrder {
		failed := p.state == kernelv1.PluginState_PLUGIN_STATE_FAILED
		unloadReason := reason
		if p.startDone != nil {
			if !failed {
				k.transition(p, kernelv1.PluginState_PLUGIN_STATE_UNLOADING, reason)
			}
			if p.stopDone == nil {
				p.beginStop()
			}
			if err := <-p.stopDone; err != nil {
				unloadReason = err.Error()
				if err != errShutdownTimeout {
					stopErr = errors.Join(stopErr, fmt.Errorf("清理插件 %s: %w", p.host.id, err))
				}
			}
		} else {
			p.cancel()
		}
		if !failed {
			k.transition(p, kernelv1.PluginState_PLUGIN_STATE_UNLOADED, unloadReason)
		}
	}
	return stopErr
}

func (p *pluginInstance) beginStop() {
	p.host.services.remove(p.host)
	p.cancel()
	done := make(chan error, 1)
	p.stopDone = done
	timer := time.NewTimer(shutdownTimeout)
	go func() {
		defer timer.Stop()
		cleaned := make(chan error, 1)
		go func() {
			// 超时的 Start 可能还在退出，等它交还资源后再按逆序清理。
			<-p.startDone
			cleaned <- p.host.stop()
		}()
		select {
		case err := <-cleaned:
			done <- err
		case <-timer.C:
			p.host.logger.Warn("插件卸载超时，继续关停", "timeout", shutdownTimeout)
			done <- errShutdownTimeout
		}
	}()
}

func (k *lifecycle) transition(p *pluginInstance, state kernelv1.PluginState, reason string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	change := &kernelv1.PluginStateChange{
		Sequence:  uint64(len(k.changes)) + 1,
		PluginId:  p.host.id,
		State:     state,
		ChangedAt: timestamppb.Now(),
		Reason:    reason,
	}
	p.state = state
	p.history = append(p.history, change)
	k.changes = append(k.changes, change)
	close(k.changed)
	k.changed = make(chan struct{})
}
