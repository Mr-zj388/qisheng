package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/fullstorydev/grpchan/inprocgrpc"
)

type pluginHost struct {
	id              string
	ctx             context.Context
	logger          *slog.Logger
	cleanups        []func() error
	canSetRequester bool
	fail            context.CancelCauseFunc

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
		return cleanupErr
	}
	h.logger.Info("插件已停止")
	return nil
}
