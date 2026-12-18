package kernel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
)

const (
	initialRestartDelay = time.Second
	maximumRestartDelay = time.Minute
	failureWindow       = 10 * time.Minute
	failureLimit        = 5
)

type pluginAttempt struct {
	host      *pluginHost
	runtime   pluginRuntime
	cancel    context.CancelFunc
	endStart  context.CancelFunc
	failure   context.Context
	startDone chan struct{}
	cleaned   chan struct{}
	stopDone  chan struct{}
	stopErr   error
	retryNow  chan struct{}
}

type attemptEventKind int

const (
	attemptStarted attemptEventKind = iota
	attemptFailed
	attemptStopped
)

type attemptEvent struct {
	plugin  *pluginInstance
	attempt *pluginAttempt
	kind    attemptEventKind
	err     error
}

func (k *lifecycle) start(ctx context.Context, p *pluginInstance) {
	instanceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	failure, fail := context.WithCancelCause(instanceCtx)
	host := k.newPluginHost(instanceCtx, p.manifest.GetId(), p.declarations)
	host.fail = fail
	host.config = p.config
	startCtx, finishStart := context.WithTimeout(instanceCtx, p.timeout)
	a := &pluginAttempt{
		host: host, runtime: newPluginRuntime(p, host, cancel), cancel: cancel,
		endStart: finishStart, failure: failure, startDone: make(chan struct{}), retryNow: make(chan struct{}, 1),
	}
	p.attempt = a
	k.transition(p, kernelv1.PluginState_PLUGIN_STATE_LOADING, cmp.Or(p.startReason, initialLoadingReason))
	p.startReason = ""

	go func() {
		result := make(chan error, 1)
		go func() {
			defer close(a.startDone)
			result <- a.runtime.start(startCtx)
		}()

		var err error
		select {
		case <-startCtx.Done():
		case <-failure.Done():
			err = context.Cause(failure)
		case err = <-result:
		}
		if errors.Is(startCtx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("插件启动超时（%s）", p.timeout)
		}
		finishStart()
		if instanceCtx.Err() != nil {
			return
		}
		k.send(ctx, attemptEvent{plugin: p, attempt: a, kind: attemptStarted, err: err})
		if err == nil {
			<-failure.Done()
			if instanceCtx.Err() == nil {
				k.send(ctx, attemptEvent{plugin: p, attempt: a, kind: attemptFailed, err: context.Cause(failure)})
			}
		}
	}()
}

func (k *lifecycle) send(ctx context.Context, event attemptEvent) {
	select {
	case k.events <- event:
	case <-ctx.Done():
	}
}

func (k *lifecycle) fail(ctx context.Context, p *pluginInstance, err error) error {
	now := time.Now()
	expired := 0
	for _, at := range p.failures {
		if now.Sub(at) < failureWindow {
			break
		}
		expired++
	}
	p.failures = append(slices.Delete(p.failures, 0, expired), now)
	reason := err.Error()
	if len(p.failures) == failureLimit {
		reason += "，10 分钟内已失败 5 次，停止自动重启"
	} else {
		if len(p.failures) == 1 {
			p.backoff = initialRestartDelay
		} else {
			p.backoff = min(2*p.backoff, maximumRestartDelay)
		}
		p.startReason = fmt.Sprintf("上次失败后退避 %s，自动重启", p.backoff)
	}
	wasRunning := p.state == kernelv1.PluginState_PLUGIN_STATE_RUNNING
	if errors.Is(err, errUnexpectedProcessExit) || errors.Is(err, errHostBridgeDisconnected) {
		// 实例已失去宿主连接，先撤下服务，再通知观察方并级联卸载必需下游。
		k.services.remove(p.attempt.host)
	}
	k.transition(p, kernelv1.PluginState_PLUGIN_STATE_FAILED, reason)
	p.attempt.host.logger.Error("插件失败", "reason", reason)
	if wasRunning {
		if shutdownErr := k.stopDependents(ctx, p, err); shutdownErr != nil {
			return shutdownErr
		}
	}
	restartAt := now
	if p.startReason != "" {
		restartAt = now.Add(p.backoff)
	}
	k.finishAttempt(ctx, p, restartAt)
	return nil
}

func (k *lifecycle) stopDependents(ctx context.Context, root *pluginInstance, cause error) error {
	rootID := root.manifest.GetId()
	if root.stopOnRuntimeFailure {
		return fmt.Errorf("插件 %s 运行失败，整体关停: %w", rootID, cause)
	}
	var stopping []*pluginInstance
	for _, p := range k.requiredDependents(root) {
		if p.state != kernelv1.PluginState_PLUGIN_STATE_RUNNING && p.state != kernelv1.PluginState_PLUGIN_STATE_LOADING {
			continue
		}
		if p.stopOnRuntimeFailure {
			// 在局部卸载之前检查策略，让整体关停使用统一的依赖逆序。
			return fmt.Errorf("插件 %s 的必需依赖发生故障，整体关停（故障插件 %s）: %w", p.manifest.GetId(), rootID, cause)
		}
		stopping = append(stopping, p)
	}
	reason := fmt.Sprintf("必需依赖的插件 %s 失败", rootID)
	for _, p := range stopping {
		p.startReason = "必需依赖已恢复，重新启动"
		k.unload(ctx, p, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, reason)
	}
	return nil
}

func (k *lifecycle) unload(ctx context.Context, p *pluginInstance, next kernelv1.PluginState, reason string) {
	if a := p.attempt; a != nil {
		if a.stopDone == nil {
			k.transition(p, kernelv1.PluginState_PLUGIN_STATE_UNLOADING, reason)
			k.finishAttempt(ctx, p, time.Now())
		}
		<-a.stopDone
	}
	k.transition(p, next, reason)
}

func (k *lifecycle) finishAttempt(ctx context.Context, p *pluginInstance, restartAt time.Time) {
	a := p.attempt
	a.beginStop()
	go func() {
		// 等待真实清理完成，同一插件的两个实例不会同时占用资源。
		select {
		case <-a.cleaned:
		case <-ctx.Done():
			return
		}
		if remaining := time.Until(restartAt); remaining > 0 {
			timer := time.NewTimer(remaining)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-a.retryNow:
			case <-ctx.Done():
				return
			}
		}
		k.send(ctx, attemptEvent{plugin: p, attempt: a, kind: attemptStopped})
	}()
}

// skipBackoff 结束退避等待，仍由原实例完成清理后通知监督循环。
func (p *pluginInstance) skipBackoff() {
	if a := p.attempt; a != nil {
		select {
		case a.retryNow <- struct{}{}:
		default:
		}
	}
}

func (a *pluginAttempt) beginStop() {
	if a.stopDone != nil {
		return
	}
	a.host.services.remove(a.host)
	_, outOfProcess := a.runtime.(*processRuntime)
	if !outOfProcess {
		a.cancel()
		a.host.closeSubscriptions()
	}
	a.endStart()
	a.cleaned = make(chan struct{})
	a.stopDone = make(chan struct{})
	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	go func() {
		defer close(a.cleaned)
		// 超时或被卸载的 Start 可能还在退出，等它交还资源再清理。
		<-a.startDone
		err := a.runtime.stop(ctx)
		if err != nil {
			a.host.logger.Error("清理插件失败", "error", err)
		}
		result <- err
	}()
	go func() {
		defer close(a.stopDone)
		defer cancel()
		select {
		case a.stopErr = <-result:
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return
			}
		case <-ctx.Done():
			// 进程外超时结束优雅等待。内核须在强杀和回收完成后才能宣布卸载。
			if outOfProcess {
				<-a.cleaned
			}
		}
		a.host.logger.Warn("插件卸载超时，继续关停", "timeout", shutdownTimeout)
		a.stopErr = errShutdownTimeout
	}()
}
