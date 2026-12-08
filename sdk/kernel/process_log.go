package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/hashicorp/go-hclog"
)

const stderrTailBytes = 16 << 10

func processPluginLogger(output io.Writer, logger *slog.Logger) *slog.Logger {
	transport := slog.NewJSONHandler(output, &slog.HandlerOptions{
		Level: slog.LevelDebug,
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			if len(groups) == 0 {
				switch attr.Key {
				case slog.MessageKey:
					attr.Key = "@message"
				case slog.LevelKey:
					attr.Key = "@level"
				case slog.TimeKey:
					attr.Key = "@timestamp"
				}
			}
			return attr
		},
	})
	if logger != nil && logger != slog.Default() {
		return slog.New(slog.NewMultiHandler(transport, logger.Handler()))
	}
	return slog.New(transport)
}

type processLogSink struct{ logger *slog.Logger }

func (s processLogSink) Accept(_ string, level hclog.Level, msg string, args ...any) {
	switch level {
	case hclog.Trace, hclog.Debug:
		s.write(slog.LevelDebug, msg, args)
	case hclog.Info:
		s.write(slog.LevelInfo, msg, args)
	case hclog.Warn:
		s.write(slog.LevelWarn, msg, args)
	case hclog.Error:
		s.write(slog.LevelError, msg, args)
	}
}

func (s processLogSink) write(level slog.Level, msg string, args []any) {
	if !s.logger.Enabled(context.Background(), level) {
		return
	}
	attrs := make([]slog.Attr, 0, len(args)/2)
	for i := 0; i+1 < len(args); i += 2 {
		key, _ := args[i].(string)
		switch key {
		case "", "plugin_id", slog.TimeKey, slog.LevelKey, slog.MessageKey, slog.SourceKey:
		default:
			attrs = append(attrs, slog.Any(key, args[i+1]))
		}
	}
	s.logger.LogAttrs(context.Background(), level, msg, attrs...)
}

type processOutput struct {
	logger         hclog.Logger
	stdout         *processLineWriter
	stderr         *processLineWriter
	nativeStderr   *processLineWriter
	nativeReadDone chan struct{}
	tail           stderrTail
}

func newProcessOutput(logger *slog.Logger) *processOutput {
	// Off 跳过 go-plugin 对原始 stderr JSON 的不安全类型断言。
	// 拦截器仍接收其内部日志及下方校验过的插件日志。
	bridge := hclog.NewInterceptLogger(&hclog.LoggerOptions{Output: io.Discard, Level: hclog.Off})
	bridge.RegisterSink(processLogSink{logger})
	output := &processOutput{
		logger: bridge, nativeReadDone: make(chan struct{}),
		tail: stderrTail{data: make([]byte, 0, stderrTailBytes)},
	}
	output.stdout = &processLineWriter{emit: func(line []byte) {
		logger.Info("插件标准输出", "stream", "stdout", "output", sanitizeProcessOutput(string(line)))
	}}
	logStderr := func(line []byte) {
		logger.Warn("插件标准错误", "stream", "stderr", "output", sanitizeProcessOutput(string(line)))
	}
	output.stderr = &processLineWriter{emit: logStderr, tail: &output.tail}
	output.nativeStderr = &processLineWriter{emit: func(line []byte) {
		if !forwardPluginLog(bridge, line) {
			logStderr(line)
		}
	}}
	return output
}

func forwardPluginLog(logger hclog.Logger, line []byte) bool {
	if !bytes.HasPrefix(bytes.TrimSpace(line), []byte{'{'}) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	var record map[string]any
	if err := decoder.Decode(&record); err != nil {
		return false
	}
	if _, err := decoder.Token(); err != io.EOF {
		return false
	}
	msg, ok := record["@message"].(string)
	if !ok {
		return false
	}
	levelName, _ := record["@level"].(string)
	level := hclog.LevelFromString(levelName)
	if level < hclog.Trace || level > hclog.Error {
		return false
	}
	delete(record, "@message")
	delete(record, "@level")
	delete(record, "@timestamp")
	fields := make([]any, 0, 2*len(record))
	for _, key := range slices.Sorted(maps.Keys(record)) {
		fields = append(fields, key, record[key])
	}
	logger.Log(level, sanitizeProcessOutput(msg), fields...)
	return true
}

type processLineWriter struct {
	mu       sync.Mutex
	line     []byte
	emit     func([]byte)
	tail     *stderrTail
	finished bool
}

func (w *processLineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	if w.tail != nil {
		w.tail.append(p)
	}
	for len(p) > 0 {
		chunk := p[:min(len(p), stderrTailBytes-len(w.line))]
		if newline := bytes.IndexByte(chunk, '\n'); newline >= 0 {
			w.line = append(w.line, chunk[:newline]...)
			w.emit(bytes.TrimSuffix(w.line, []byte{'\r'}))
			w.line = w.line[:0]
			p = p[newline+1:]
			continue
		}
		w.line = append(w.line, chunk...)
		p = p[len(chunk):]
		if len(w.line) == stderrTailBytes {
			w.emit(w.line)
			w.line = w.line[:0]
		}
	}
	if w.finished && len(w.line) != 0 {
		w.emit(w.line)
		w.line = w.line[:0]
	}
	return n, nil
}

func (w *processLineWriter) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finished = true
	if len(w.line) != 0 {
		w.emit(w.line)
		w.line = w.line[:0]
	}
}

type stderrTail struct {
	mu        sync.Mutex
	data      []byte
	truncated bool
}

func (t *stderrTail) append(p []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if excess := len(t.data) + len(p) - stderrTailBytes; excess > 0 {
		t.truncated = true
		if len(p) >= stderrTailBytes {
			t.data = append(t.data[:0], p[len(p)-stderrTailBytes:]...)
			return
		}
		t.data = append(t.data[:0], t.data[excess:]...)
	}
	t.data = append(t.data, p...)
}

func (o *processOutput) withCrashTail(err error) error {
	// 运行时 panic 写入继承的 stderr。先允许读完已写入的字节，
	// 同时限制孙进程仍持有管道时的等待。
	select {
	case <-o.nativeReadDone:
	case <-time.After(100 * time.Millisecond):
	}
	o.tail.mu.Lock()
	defer o.tail.mu.Unlock()
	text := strings.TrimSpace(sanitizeProcessOutput(string(o.tail.data)))
	if text == "" {
		return err
	}
	label := "不可信 stderr 尾部"
	if o.tail.truncated {
		label += "（已截断）"
	}
	return fmt.Errorf("%w；%s：%s", err, label, text)
}

func sanitizeProcessOutput(text string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		case unicode.ReplacementChar:
			return '?'
		default:
			if !unicode.IsPrint(r) {
				return '?'
			}
			return r
		}
	}, text)
}
