package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const sseHeartbeatInterval = 15 * time.Second

// ErrSSEHead 表示 HEAD 请求的响应头已写入，处理器应直接返回。
var ErrSSEHead = errors.New("SSE HEAD 响应已完成")

// SSEWriter 在一次 HTTP 请求内串行写入事件和空闲心跳。
type SSEWriter struct {
	writer     http.ResponseWriter
	controller *http.ResponseController
	ctx        context.Context
	cancel     context.CancelCauseFunc
	done       chan struct{}

	mu            sync.Mutex
	nextHeartbeat time.Time
}

// NewSSEWriter 写出并刷新 SSE 响应头。调用方应先完成校验。
// HEAD 只写响应头并返回 ErrSSEHead。成功取得写入器后，处理器返回前应调用 Close。
func NewSSEWriter(w http.ResponseWriter, r *http.Request) (*SSEWriter, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return nil, ErrSSEHead
	}
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		return nil, fmt.Errorf("刷新 SSE 响应头: %w", err)
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	stream := &SSEWriter{
		writer: w, controller: controller, ctx: ctx, cancel: cancel, done: make(chan struct{}),
		nextHeartbeat: time.Now().Add(sseHeartbeatInterval),
	}
	go stream.heartbeat(time.NewTimer(time.Until(stream.nextHeartbeat)))
	return stream, nil
}

// LastEventID 返回客户端通过 Last-Event-ID 请求头提供的续传位置。
func LastEventID(r *http.Request) string {
	return r.Header.Get("Last-Event-ID")
}

// Context 在请求取消、写入失败或 Close 时结束。可用 context.Cause 读取原因。
func (s *SSEWriter) Context() context.Context { return s.ctx }

// Close 停止心跳并等待正在进行的写入完成。可重复调用。
// 流建立后要用 WriteError 中止隧道响应时，应先调用 Close。
func (s *SSEWriter) Close() {
	s.mu.Lock()
	s.cancel(nil)
	s.mu.Unlock()
	<-s.done
}

// WriteEvent 将消息编码为 protojson，写出完整事件并立即刷新。
func (s *SSEWriter) WriteEvent(id, event string, message proto.Message) error {
	if strings.ContainsAny(id, "\r\n\x00") || !utf8.ValidString(id) {
		return fmt.Errorf("SSE 事件 ID 必须是无换行和 NUL 的 UTF-8 字符串")
	}
	if strings.ContainsAny(event, "\r\n") || !utf8.ValidString(event) {
		return fmt.Errorf("SSE 事件类型必须是单行 UTF-8 字符串")
	}
	data, err := protojson.Marshal(message)
	if err != nil {
		return fmt.Errorf("编码 SSE 事件数据: %w", err)
	}
	frame := fmt.Sprintf("id: %s\nevent: %s\ndata: %s\n\n", id, event, data)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeFrame(frame)
}

// writeFrame 由持有 mu 的调用方写出事件或心跳。
func (s *SSEWriter) writeFrame(frame string) error {
	if err := context.Cause(s.ctx); err != nil {
		return err
	}
	if _, err := io.WriteString(s.writer, frame); err != nil {
		err = fmt.Errorf("写入 SSE 响应: %w", err)
		s.cancel(err)
		return err
	}
	if err := s.controller.Flush(); err != nil {
		err = fmt.Errorf("刷新 SSE 响应: %w", err)
		s.cancel(err)
		return err
	}
	s.nextHeartbeat = time.Now().Add(sseHeartbeatInterval)
	return nil
}

func (s *SSEWriter) heartbeat(timer *time.Timer) {
	defer close(s.done)
	defer timer.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-timer.C:
			s.mu.Lock()
			// 事件可能已顺延心跳时间，按最近一次成功刷新重新计算剩余时间。
			remaining := time.Until(s.nextHeartbeat)
			var err error
			if remaining <= 0 {
				err = s.writeFrame(": keep-alive\n\n")
				remaining = time.Until(s.nextHeartbeat)
			}
			s.mu.Unlock()
			if err != nil {
				return
			}
			timer.Reset(remaining)
		}
	}
}
