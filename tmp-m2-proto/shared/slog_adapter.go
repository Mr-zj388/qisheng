package shared

import (
	"context"
	"io"
	"log"
	"log/slog"

	"github.com/hashicorp/go-hclog"
)

// SlogHCLogger 将 hclog.Logger 转发到 *slog.Logger，用于验证 go-plugin 宿主日志接入。
type SlogHCLogger struct {
	logger *slog.Logger
	name   string
	level  hclog.Level
}

func NewSlogHCLogger(logger *slog.Logger, name string) *SlogHCLogger {
	return &SlogHCLogger{logger: logger, name: name, level: hclog.Trace}
}

func (l *SlogHCLogger) Log(level hclog.Level, msg string, args ...any) {
	var sl slog.Level
	switch level {
	case hclog.Trace, hclog.Debug:
		sl = slog.LevelDebug
	case hclog.Info:
		sl = slog.LevelInfo
	case hclog.Warn:
		sl = slog.LevelWarn
	case hclog.Error:
		sl = slog.LevelError
	default:
		sl = slog.LevelInfo
	}
	l.logger.Log(context.Background(), sl, msg, args...)
}

func (l *SlogHCLogger) Trace(msg string, args ...any) { l.Log(hclog.Trace, msg, args...) }
func (l *SlogHCLogger) Debug(msg string, args ...any) { l.Log(hclog.Debug, msg, args...) }
func (l *SlogHCLogger) Info(msg string, args ...any)  { l.Log(hclog.Info, msg, args...) }
func (l *SlogHCLogger) Warn(msg string, args ...any)  { l.Log(hclog.Warn, msg, args...) }
func (l *SlogHCLogger) Error(msg string, args ...any) { l.Log(hclog.Error, msg, args...) }

func (l *SlogHCLogger) IsTrace() bool { return l.level <= hclog.Trace }
func (l *SlogHCLogger) IsDebug() bool { return l.level <= hclog.Debug }
func (l *SlogHCLogger) IsInfo() bool  { return l.level <= hclog.Info }
func (l *SlogHCLogger) IsWarn() bool  { return l.level <= hclog.Warn }
func (l *SlogHCLogger) IsError() bool { return l.level <= hclog.Error }

func (l *SlogHCLogger) ImpliedArgs() []any { return nil }
func (l *SlogHCLogger) With(args ...any) hclog.Logger {
	return &SlogHCLogger{logger: l.logger.With(args...), name: l.name, level: l.level}
}
func (l *SlogHCLogger) Name() string { return l.name }
func (l *SlogHCLogger) Named(name string) hclog.Logger {
	full := name
	if l.name != "" {
		full = l.name + "." + name
	}
	return &SlogHCLogger{logger: l.logger.With("component", full), name: full, level: l.level}
}
func (l *SlogHCLogger) ResetNamed(name string) hclog.Logger {
	return &SlogHCLogger{logger: l.logger.With("component", name), name: name, level: l.level}
}
func (l *SlogHCLogger) SetLevel(level hclog.Level) { l.level = level }
func (l *SlogHCLogger) GetLevel() hclog.Level      { return l.level }
func (l *SlogHCLogger) StandardLogger(opts *hclog.StandardLoggerOptions) *log.Logger {
	return slog.NewLogLogger(l.logger.Handler(), slog.LevelInfo)
}
func (l *SlogHCLogger) StandardWriter(opts *hclog.StandardLoggerOptions) io.Writer {
	return io.Discard
}
