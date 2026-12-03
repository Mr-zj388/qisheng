//go:build !dev

package server

import (
	"log/slog"
	"net/http"
)

type developmentFrontend struct{}

func newDevelopmentFrontend(*slog.Logger) (developmentFrontend, error) {
	return developmentFrontend{}, nil
}

func (developmentFrontend) wrap(_ loginHandler, next http.Handler) http.Handler { return next }
func (developmentFrontend) close() error                                        { return nil }
func allowDevelopmentHMR(*http.Request, string) bool                            { return false }
func applyDevelopmentCSP(http.Header, string)                                   {}
