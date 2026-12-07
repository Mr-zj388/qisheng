package kernel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/fullstorydev/grpchan/inprocgrpc"
)

type pluginHost struct {
	id              string
	instanceID      uint64
	ctx             context.Context
	logger          *slog.Logger
	cleanups        []func() error
	canSetRequester bool
	fail            context.CancelCauseFunc
	config          json.RawMessage

	eventBroker       *eventBroker
	eventDeclarations eventDeclarations
	subscriptions     map[*eventSubscription]struct{}

	services     *serviceRegistry
	channel      *inprocgrpc.Channel
	provides     map[string]serviceProvision
	dependencies map[string]struct{}
	registerMu   sync.Mutex
	registerErr  error
	sealed       bool

	rpcMu      sync.Mutex
	activeRPCs sync.WaitGroup
	closing    bool
}

func (h *pluginHost) Logger() *slog.Logger {
	return h.logger
}

func (h *pluginHost) Config(dst any) error {
	h.registerMu.Lock()
	starting := !h.sealed && h.ctx.Err() == nil
	h.registerMu.Unlock()
	if !starting {
		return fmt.Errorf("只能在插件 %s 启动期间读取配置", h.id)
	}
	if err := json.Unmarshal(h.config, dst); err != nil {
		return fmt.Errorf("解码插件 %s 的配置: %w", h.id, err)
	}
	return nil
}

func (h *pluginHost) Go(task func(context.Context) error) {
	done := make(chan struct{})
	h.Defer(func() error {
		<-done
		return nil
	})
	go func() {
		defer close(done)
		var err error
		defer func() {
			if recovered := recover(); recovered != nil {
				err = fmt.Errorf("受管 goroutine panic: %v", recovered)
			}
			if err != nil && h.ctx.Err() == nil {
				h.fail(err)
			}
		}()
		if taskErr := task(h.ctx); taskErr != nil {
			err = fmt.Errorf("受管 goroutine 返回错误: %w", taskErr)
		}
	}()
}

func (h *pluginHost) Defer(cleanup func() error) {
	h.cleanups = append(h.cleanups, cleanup)
}

func (h *pluginHost) stop() error {
	h.rpcMu.Lock()
	h.closing = true
	h.rpcMu.Unlock()
	h.activeRPCs.Wait()

	var cleanupErr error
	for _, cleanup := range slices.Backward(h.cleanups) {
		if err := cleanup(); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	if cleanupErr != nil {
		h.services.requesters.revokeInstance(h.instanceID, h.logger)
		return cleanupErr
	}
	h.services.requesters.revokeInstance(h.instanceID, h.logger)
	h.logger.Info("插件已停止")
	return nil
}
