package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"go.yaml.in/yaml/v4"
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
	broadcast eventBroker
	logger    *slog.Logger
	plugins   []*pluginInstance
	byID      map[string]*pluginInstance
	stopOrder []*pluginInstance
	events    chan attemptEvent
	controls  chan controlRequest
	statePath string
	enabled   map[string]bool
	startedAt *timestamppb.Timestamp
	cancel    context.CancelCauseFunc
	started   chan error
	closed    chan struct{}
	err       error

	mu      sync.Mutex
	changes []*kernelv1.PluginStateChange
	changed chan struct{}
}

type pluginInstance struct {
	plugin               sdk.Plugin
	process              ProcessCommand
	manifest             *kernelv1.Manifest
	declarations         pluginDeclarations
	timeout              time.Duration
	critical             bool
	stopOnRuntimeFailure bool
	config               json.RawMessage
	dependencies         []*kernelv1.PluginDependency
	state                kernelv1.PluginState
	history              []*kernelv1.PluginStateChange
	attempt              *pluginAttempt
	startReason          string
	failures             []time.Time
	backoff              time.Duration
	executionMode        kernelv1.ExecutionMode
	pid                  uint32
	starts               uint32
}

// processPlugin 是宿主侧的进程外插件适配器。Start 成功后 PID 返回当前实例的进程号。
type processPlugin interface {
	sdk.Plugin
	PID() uint32
}

// Options 指定内核的启停状态存储、组合故障策略和按插件 ID 索引的配置。
type Options struct {
	// DataDir 指定启停状态的存储目录。留空时不读取状态文件，也不允许持久化启停。
	DataDir string
	// CriticalPluginIDs 指定影响就绪状态的关键插件，其启动失败会使内核退出。
	CriticalPluginIDs []string
	// StopOnRuntimeFailurePluginIDs 指定运行中故障或受必需依赖故障影响时触发整体关停的插件。
	StopOnRuntimeFailurePluginIDs []string
	// ProfileEnabled 指定组合的启停默认值，缺省启用。
	ProfileEnabled map[string]bool
	// UserEnabled 覆盖组合的启停默认值，内核状态文件的设置优先。
	UserEnabled map[string]bool
	// ProfileConfig 指定组合提供的插件配置。
	ProfileConfig map[string]yaml.Node
	// UserConfig 指定用户对插件配置的覆盖。
	UserConfig map[string]yaml.Node
	// OutOfProcess 指定由独立命令运行的插件。清单仍由 plugins 中对应的项提供。
	OutOfProcess map[string]ProcessCommand
}

// Run 运行选定的插件，直到收到关停请求、上下文取消或故障策略要求关停。
func Run(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin, options Options) error {
	k, err := launch(ctx, logger, plugins, options)
	if err != nil {
		return err
	}
	<-k.closed
	return k.err
}

// Start 等待当前可启动的插件结束加载，返回可重复调用的关停函数。
// 上下文取消或收到 StopKernel 也会触发关停。
func Start(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin, options Options) (func() error, error) {
	k, err := launch(ctx, logger, plugins, options)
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

func launch(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin, options Options) (*lifecycle, error) {
	k := &lifecycle{
		services:  &serviceRegistry{requesters: newRequesterStore(), providers: make(map[string]map[string]serviceProvider)},
		broadcast: eventBroker{topics: make(map[string]map[*eventSubscription]struct{})},
		logger:    logger,
		events:    make(chan attemptEvent),
		controls:  make(chan controlRequest),
		startedAt: timestamppb.Now(),
		started:   make(chan error, 1),
		closed:    make(chan struct{}),
		changed:   make(chan struct{}),
	}
	ctx, k.cancel = context.WithCancelCause(ctx)
	serviceHost, err := k.prepare(context.WithoutCancel(ctx), plugins, options)
	if err != nil {
		k.cancel(err)
		return nil, err
	}
	go func() {
		defer close(k.closed)
		runErr := k.run(ctx)
		k.cancel(runErr)
		cause := context.Cause(ctx)
		reason := "内核正在关停"
		switch {
		case runErr != nil:
			reason = runErr.Error()
		case cause == errStopKernel:
			reason = cause.Error()
		}
		stopErr := errors.Join(k.stop(reason), serviceHost())
		if cause == errStopKernel && stopErr != nil {
			logger.Error("关停内核时清理失败", "error", stopErr)
			stopErr = nil
		}
		k.err = errors.Join(runErr, stopErr)
	}()
	return k, nil
}

func (k *lifecycle) run(ctx context.Context) (err error) {
	started := k.started
	defer func() {
		if started != nil {
			started <- err
		}
	}()
	for ctx.Err() == nil {
		loading := false
		for _, p := range k.plugins {
			canStart := p.state == kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES ||
				(p.state == kernelv1.PluginState_PLUGIN_STATE_FAILED && p.startReason != "")
			if canStart && p.attempt == nil && k.dependenciesReady(p) {
				k.start(ctx, p)
			}
			loading = loading || p.state == kernelv1.PluginState_PLUGIN_STATE_LOADING
		}
		if started != nil && !loading {
			started <- nil
			started = nil
		}
		select {
		case <-ctx.Done():
			return nil
		case event := <-k.events:
			if err := k.handleEvent(ctx, event); err != nil {
				return err
			}
		case request := <-k.controls:
			request.result <- k.applyControl(ctx, request)
		}
	}
	return nil
}

func (k *lifecycle) handleEvent(ctx context.Context, event attemptEvent) error {
	p, a := event.plugin, event.attempt
	if p.attempt != a || ctx.Err() != nil {
		return nil
	}
	switch event.kind {
	case attemptStarted:
		if p.state != kernelv1.PluginState_PLUGIN_STATE_LOADING {
			return nil
		}
		err := event.err
		if err == nil {
			err = context.Cause(a.failure)
		}
		if err == nil {
			err = a.host.publish(a.runtime.connection())
		}
		if err == nil {
			var pid uint32
			if process, ok := p.plugin.(processPlugin); ok {
				pid = process.PID()
			}
			k.transitionWithPID(p, kernelv1.PluginState_PLUGIN_STATE_RUNNING, "插件已启动", pid)
			a.host.logger.Info("插件已启动")
			return nil
		}
		if p.critical {
			k.transition(p, kernelv1.PluginState_PLUGIN_STATE_FAILED, err.Error())
			return &CriticalPluginStartError{PluginID: p.manifest.GetId(), Err: err}
		}
		return k.fail(ctx, p, err)
	case attemptFailed:
		if p.state == kernelv1.PluginState_PLUGIN_STATE_RUNNING {
			return k.fail(ctx, p, event.err)
		}
	case attemptStopped:
		p.attempt = nil
		if p.state == kernelv1.PluginState_PLUGIN_STATE_FAILED && p.startReason != "" && !k.dependenciesReady(p) {
			k.transition(p, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, "退避结束，等待必需依赖恢复")
		}
	}
	return nil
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

func (k *lifecycle) stop(reason string) error {
	var stopErr error
	for _, p := range k.stopOrder {
		failed := p.state == kernelv1.PluginState_PLUGIN_STATE_FAILED
		disabled := p.state == kernelv1.PluginState_PLUGIN_STATE_DISABLED
		unloadReason := reason
		if a := p.attempt; a != nil {
			if !failed && !disabled && p.state != kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES {
				k.transition(p, kernelv1.PluginState_PLUGIN_STATE_UNLOADING, reason)
			}
			a.beginStop()
			<-a.stopDone
			if err := a.stopErr; err != nil {
				unloadReason = err.Error()
				if err != errShutdownTimeout {
					stopErr = errors.Join(stopErr, fmt.Errorf("清理插件 %s: %w", a.host.id, err))
				}
			}
		}
		if !failed && !disabled {
			k.transition(p, kernelv1.PluginState_PLUGIN_STATE_UNLOADED, unloadReason)
		}
	}
	return stopErr
}

func (k *lifecycle) transition(p *pluginInstance, state kernelv1.PluginState, reason string) {
	k.transitionWithPID(p, state, reason, 0)
}

func (k *lifecycle) transitionWithPID(p *pluginInstance, state kernelv1.PluginState, reason string, pid uint32) {
	k.mu.Lock()
	defer k.mu.Unlock()
	change := &kernelv1.PluginStateChange{
		Sequence:  uint64(len(k.changes)) + 1,
		PluginId:  p.manifest.GetId(),
		State:     state,
		ChangedAt: timestamppb.Now(),
		Reason:    reason,
	}
	p.state = state
	p.pid = pid
	if state == kernelv1.PluginState_PLUGIN_STATE_LOADING {
		p.starts++
	}
	p.history = append(p.history, change)
	k.changes = append(k.changes, change)
	close(k.changed)
	k.changed = make(chan struct{})
}
