package kernel

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
)

const (
	initialRestartDelay = time.Second
	maximumRestartDelay = time.Minute
	failureWindow       = 10 * time.Minute
	failureLimit        = 5
)

type pluginAttempt struct {
	host      *pluginHost
	cancel    context.CancelFunc
	failure   context.Context
	startDone chan struct{}
	cleaned   chan struct{}
	stopDone  chan struct{}
	stopErr   error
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
	a := &pluginAttempt{host: host, cancel: cancel, failure: failure, startDone: make(chan struct{})}
	p.attempt = a
	k.transition(p, kernelv1.PluginState_PLUGIN_STATE_LOADING, cmp.Or(p.startReason, "必需依赖已就绪"))
	p.startReason = ""

	startCtx, finishStart := context.WithTimeout(instanceCtx, p.timeout)
	go func() {
		result := make(chan error, 1)
		go func() {
			defer close(a.startDone)
			result <- p.plugin.Start(instanceCtx, host)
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

func (k *lifecycle) fail(ctx context.Context, p *pluginInstance, err error) {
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
	k.transition(p, kernelv1.PluginState_PLUGIN_STATE_FAILED, reason)
	p.attempt.host.logger.Error("插件失败", "reason", reason)
	if wasRunning {
		k.stopDependents(ctx, p)
	}
	restartAt := now
	if p.startReason != "" {
		restartAt = now.Add(p.backoff)
	}
	k.finishAttempt(ctx, p, restartAt)
}

func (k *lifecycle) stopDependents(ctx context.Context, root *pluginInstance) {
	rootID := root.manifest.GetId()
	affected := map[string]bool{rootID: true}
	for _, p := range slices.Backward(k.stopOrder) {
		for _, dep := range p.dependencies {
			providers := dep.GetProviderPluginIds()
			if !dep.GetOptional() && len(providers) > 0 && affected[providers[0]] {
				affected[p.manifest.GetId()] = true
				break
			}
		}
	}
	reason := fmt.Sprintf("必需依赖的插件 %s 失败", rootID)
	for _, p := range k.stopOrder {
		if p == root || !affected[p.manifest.GetId()] ||
			(p.state != kernelv1.PluginState_PLUGIN_STATE_RUNNING && p.state != kernelv1.PluginState_PLUGIN_STATE_LOADING) {
			continue
		}
		a := p.attempt
		k.transition(p, kernelv1.PluginState_PLUGIN_STATE_UNLOADING, reason)
		a.beginStop()
		<-a.stopDone
		k.transition(p, kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES, reason)
		p.startReason = "必需依赖已恢复，重新启动"
		k.finishAttempt(ctx, p, time.Now())
	}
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
			case <-ctx.Done():
				return
			}
		}
		k.send(ctx, attemptEvent{plugin: p, attempt: a, kind: attemptStopped})
	}()
}

func (a *pluginAttempt) beginStop() {
	if a.stopDone != nil {
		return
	}
	a.host.services.remove(a.host)
	a.cancel()
	a.host.closeSubscriptions()
	a.cleaned = make(chan struct{})
	a.stopDone = make(chan struct{})
	result := make(chan error, 1)
	timer := time.NewTimer(shutdownTimeout)
	go func() {
		defer close(a.cleaned)
		// 超时或被卸载的 Start 可能还在退出，等它交还资源再清理。
		<-a.startDone
		err := a.host.stop()
		if err != nil {
			a.host.logger.Error("清理插件失败", "error", err)
		}
		result <- err
	}()
	go func() {
		defer close(a.stopDone)
		defer timer.Stop()
		select {
		case a.stopErr = <-result:
		case <-timer.C:
			a.host.logger.Warn("插件卸载超时，继续关停", "timeout", shutdownTimeout)
			a.stopErr = errShutdownTimeout
		}
	}()
}
