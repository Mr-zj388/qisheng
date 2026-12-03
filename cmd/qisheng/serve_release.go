//go:build !dev

package main

import "context"

func watchDevelopmentShutdown(ctx context.Context) (context.Context, error) { return ctx, nil }
