package kernel

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hashicorp/go-hclog"
)

const stderrTailBytes = 16 << 10
const maxDebugRecordBytes = 256 << 10

// 读端关闭后，go-plugin 还要将 64 KiB 读缓冲中的末行交给 nativeStderr。
const crashTailTimeout = nativeOutputCloseTimeout + 100*time.Millisecond

// processPluginLogger 在消息正文前写出级别。首片只用于筛选候选，完整记录仍须解码。
var debugLogPrefix = regexp.MustCompile(`^\s*\{\s*(?:"@timestamp"\s*:\s*"[^"]*"\s*,\s*)?"@level"\s*:\s*"(?i:debug|trace)"\s*,\s*"@message"\s*:\s*"`)

// go-plugin 按 GetLevel 判断是否解析原始 stderr。NullLogger 自身返回
// NoLevel，须显式声明 Off，并让派生的传输日志器保持无输出。
type silentProcessLogger struct{ hclog.Logger }

func (silentProcessLogger) GetLevel() hclog.Level            { return hclog.Off }
func (l silentProcessLogger) Named(string) hclog.Logger      { return l }
func (l silentProcessLogger) ResetNamed(string) hclog.Logger { return l }
func (l silentProcessLogger) With(...any) hclog.Logger       { return l }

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

func (s processLogSink) log(level hclog.Level, msg string, args []any) {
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
		key = sanitizeProcessOutput(key)
		switch key {
		case "", "plugin_id", slog.TimeKey, slog.LevelKey, slog.MessageKey, slog.SourceKey:
		default:
			attrs = append(attrs, slog.Any(key, sanitizeProcessLogValue(args[i+1])))
		}
	}
	s.logger.LogAttrs(context.Background(), level, msg, attrs...)
}

type processOutput struct {
	marker         string
	stdout         *processLineWriter
	stderr         *processLineWriter
	nativeStderr   *processLineWriter
	nativeReadDone chan struct{}
	candidate      []byte // 与当前行一同受 nativeStderr.mu 保护。
	tail           stderrTail
}

func newProcessOutput(logger *slog.Logger) *processOutput {
	output := &processOutput{
		marker: rand.Text(), nativeReadDone: make(chan struct{}),
		tail: stderrTail{data: make([]byte, 0, stderrTailBytes)},
	}
	output.stdout = &processLineWriter{
		marker: output.marker, drained: make(chan struct{}), emit: func(line []byte, _, _ bool) {
			if len(line) != 0 {
				logger.Info("插件标准输出", "stream", "stdout", "output", sanitizeProcessOutput(string(line)))
			}
		},
	}
	logStderr := func(line []byte, _, _ bool) {
		if len(line) != 0 {
			logger.Warn("插件标准错误", "stream", "stderr", "output", sanitizeProcessOutput(string(line)))
		}
	}
	output.stderr = &processLineWriter{
		marker: output.marker, drained: make(chan struct{}), emit: logStderr, tail: &output.tail,
	}
	sink := processLogSink{logger}
	output.nativeStderr = &processLineWriter{emit: func(line []byte, first, last bool) {
		if output.candidate != nil || (first && !last && debugLogPrefix.Match(line)) {
			if len(output.candidate)+len(line) > maxDebugRecordBytes {
				// 超出校验预算，按原生 stderr 保留尾部，后续分片也不再尝试过滤。
				output.tail.append(output.candidate)
				logStderr(output.candidate, true, false)
				output.candidate = nil
			} else {
				output.candidate = append(output.candidate, line...)
				if !last {
					return
				}
				line, output.candidate, first = output.candidate, nil, true
			}
		}
		level := hclog.NoLevel
		if first && last {
			level = readPluginLog(line, &sink)
			if isDebugLevel(level) {
				return
			}
		}
		if last {
			output.tail.append(append(line, '\n'))
		} else {
			output.tail.append(line)
		}
		if level == hclog.NoLevel {
			logStderr(line, first, last)
		}
	}}
	return output
}

func isDebugLevel(level hclog.Level) bool {
	return level == hclog.Debug || level == hclog.Trace
}

// 只在整行是有效的结构化记录时返回级别。读取崩溃快照时传 nil，避免重复转发。
func readPluginLog(line []byte, sink *processLogSink) hclog.Level {
	if !bytes.HasPrefix(bytes.TrimSpace(line), []byte{'{'}) {
		return hclog.NoLevel
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.UseNumber()
	var record map[string]any
	if err := decoder.Decode(&record); err != nil {
		return hclog.NoLevel
	}
	if _, err := decoder.Token(); err != io.EOF {
		return hclog.NoLevel
	}
	msg, ok := record["@message"].(string)
	if !ok {
		return hclog.NoLevel
	}
	levelName, _ := record["@level"].(string)
	level := hclog.LevelFromString(levelName)
	if level < hclog.Trace || level > hclog.Error {
		return hclog.NoLevel
	}
	if sink == nil {
		return level
	}
	delete(record, "@message")
	delete(record, "@level")
	delete(record, "@timestamp")
	fields := make([]any, 0, 2*len(record))
	for _, key := range slices.Sorted(maps.Keys(record)) {
		fields = append(fields, key, record[key])
	}
	sink.log(level, sanitizeProcessOutput(msg), fields)
	return level
}

func sanitizeProcessLogValue(value any) any {
	switch value := value.(type) {
	case string:
		return sanitizeProcessOutput(value)
	case []any:
		for i, item := range value {
			value[i] = sanitizeProcessLogValue(item)
		}
		return value
	case map[string]any:
		clean := make(map[string]any, len(value))
		for key, item := range value {
			clean[sanitizeProcessOutput(key)] = sanitizeProcessLogValue(item)
		}
		return clean
	default:
		return value
	}
}

type processLineWriter struct {
	mu         sync.Mutex
	line       []byte
	emit       func(line []byte, first, last bool)
	tail       *stderrTail
	marker     string
	drained    chan struct{}
	fragmented bool
	finished   bool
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
			w.flushLine(true)
			p = p[newline+1:]
			continue
		}
		w.line = append(w.line, chunk...)
		p = p[len(chunk):]
		if len(w.line) == stderrTailBytes {
			w.flushLine(false)
		}
	}
	if w.finished && len(w.line) != 0 {
		w.flushLine(false)
	}
	return n, nil
}

func (w *processLineWriter) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finished = true
	if len(w.line) != 0 || w.fragmented {
		w.flushLine(false)
	}
}

// 调用方持有 w.mu。只有完整的同步输出行可以确认排空。
func (w *processLineWriter) flushLine(newline bool) {
	line := w.line
	last := newline || w.finished
	if last {
		line = bytes.TrimSuffix(line, []byte{'\r'})
	} else {
		// 只在完整字符后切分，把未写完的 UTF-8 字符留给下一片。
		i := len(line) - 1
		for i > 0 && !utf8.RuneStart(line[i]) {
			i--
		}
		if !utf8.FullRune(line[i:]) {
			line = line[:i]
		}
	}
	if !w.fragmented && newline && w.marker != "" && string(line) == w.marker {
		close(w.drained)
		w.marker = ""
	} else if len(line) != 0 || w.fragmented {
		w.emit(line, !w.fragmented, last)
	}
	w.fragmented = !last
	if last {
		w.line = w.line[:0]
	} else {
		w.line = append(w.line[:0], w.line[len(line):]...)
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

// 调用方持有 nativeStderr.mu。按 EOF 处理当前行，但不改变读端的缓冲或重复转发日志。
func (o *processOutput) pendingStderr() []byte {
	w := o.nativeStderr
	if len(w.line) == 0 && !w.fragmented {
		return nil
	}
	line := slices.Concat(o.candidate, bytes.TrimSuffix(w.line, []byte{'\r'}))
	if (!w.fragmented || o.candidate != nil) && len(line) <= maxDebugRecordBytes {
		if isDebugLevel(readPluginLog(line, nil)) {
			return nil
		}
	}
	return append(line, '\n')
}

func (o *processOutput) withCrashTail(err error) error {
	// 等 runner 关闭管道并冲刷末行。超时后只能取已交给内核的字节，
	// 读协程若仍阻塞在日志器里，则只使用已收集的尾部。
	var pending []byte
	select {
	case <-o.nativeReadDone:
	case <-time.After(crashTailTimeout):
		if o.nativeStderr.mu.TryLock() {
			defer o.nativeStderr.mu.Unlock()
			pending = o.pendingStderr()
		}
	}
	o.tail.mu.Lock()
	defer o.tail.mu.Unlock()
	tail, truncated := o.tail.data, o.tail.truncated
	if len(pending) != 0 {
		snapshot := stderrTail{data: bytes.Clone(tail), truncated: truncated}
		snapshot.append(pending)
		tail, truncated = snapshot.data, snapshot.truncated
	}
	// 截断点可能落在一个多字节字符中间，跳过开头残留的续字节。
	for truncated && len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	data := strings.ReplaceAll(string(tail), "\n"+o.marker+"\n", "\n")
	text := strings.TrimSpace(sanitizeProcessOutput(data))
	if text == "" {
		return fmt.Errorf("%w（同步输出可能未排空）", err)
	}
	label := "不可信 stderr 尾部"
	if truncated {
		label += "（已截断）"
	}
	label += "（同步输出可能未排空）"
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
