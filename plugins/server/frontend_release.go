//go:build !dev

package server

import (
	"log/slog"
	"net/http"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
)

type developmentFrontend struct{}

func newDevelopmentFrontend(*slog.Logger) (developmentFrontend, error) {
	return developmentFrontend{}, nil
}

func (developmentFrontend) wrap(_ loginHandler, _ kernelv1.PluginServiceClient, next http.Handler) http.Handler {
	return next
}
func (developmentFrontend) close() error             { return nil }
func allowDevelopmentHMR(*http.Request, string) bool { return false }
func applyDevelopmentCSP(http.Header, string)        {}
