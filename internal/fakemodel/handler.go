package fakemodel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

type Request struct {
	Method   string
	Path     string
	Header   http.Header
	Body     []byte
	Snapshot *FileSnapshot
	IsChat   bool
}

// Server 按收到完整聊天请求的顺序分配响应。流的播放可以并行进行。
type Server struct {
	script Script
	wait   func(context.Context, time.Duration) error
	gates  map[string]*gate

	mu       sync.Mutex
	requests []Request
	next     int
}

type gate struct {
	open    chan struct{}
	release sync.Once
}

// New 校验并保存剧本快照。wait 为 nil 时使用真实时钟，自定义等待应响应上下文取消。
func New(script Script, wait func(context.Context, time.Duration) error) (*Server, error) {
	snapshot, err := snapshotScript(script)
	if err != nil {
		return nil, err
	}
	if wait == nil {
		wait = func(ctx context.Context, delay time.Duration) error {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-timer.C:
				return nil
			}
		}
	}
	gates := make(map[string]*gate)
	for _, response := range snapshot.Responses {
		for _, chunk := range response.Chunks {
			if name := chunk.BeforeGate; name != "" && gates[name] == nil {
				gates[name] = &gate{open: make(chan struct{})}
			}
		}
	}
	return &Server{script: snapshot, wait: wait, gates: gates}, nil
}

// ReleaseGate 放行同名闸门的全部等待者。已放行的闸门保持开启，未知名称返回 false。
func (s *Server) ReleaseGate(name string) bool {
	g := s.gates[name]
	if g == nil {
		return false
	}
	g.release.Do(func() { close(g.open) })
	return true
}

// Requests 返回已收到的请求快照。Path 是包括查询串的请求目标。
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	requests := slices.Clone(s.requests)
	for i := range requests {
		requests[i].Header = requests[i].Header.Clone()
		requests[i].Body = slices.Clone(requests[i].Body)
		if snapshot := requests[i].Snapshot; snapshot != nil {
			requests[i].Snapshot = new(*snapshot)
		}
	}
	return requests
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	anthropic := r.URL.Path == "/v1/messages"
	chat := (r.URL.Path == "/chat/completions" || r.URL.Path == "/responses" || anthropic) && r.Method == http.MethodPost
	geminiModel, gemini := strings.CutPrefix(r.URL.Path, "/v1beta/models/")
	geminiModel, stream := strings.CutSuffix(geminiModel, ":streamGenerateContent")
	gemini = gemini && stream && r.Method == http.MethodPost
	var snapshot *FileSnapshot
	if file := s.script.SnapshotFile; (chat || gemini) && file != "" {
		// 在读请求体和响应之前读取，控制接口稍后只返回已捕获的内容。
		content, err := os.ReadFile(file)
		snapshot = &FileSnapshot{Content: string(content)}
		if err != nil {
			snapshot.Error = err.Error()
		}
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeChatError(w, chatError{status: http.StatusBadRequest, message: "无法读取请求体", kind: "invalid_request_error"})
		return
	}
	header := r.Header.Clone()
	header.Set("Host", r.Host)
	record := Request{Method: r.Method, Path: r.URL.RequestURI(), Header: header, Body: body, Snapshot: snapshot}

	var input struct {
		Model string `json:"model"`
	}
	if chat {
		err = json.Unmarshal(body, &input)
	}
	if gemini {
		var payload struct{ Contents []json.RawMessage }
		err = json.Unmarshal(body, &payload)
		input.Model = geminiModel
		if r.URL.Query().Get("alt") != "sse" || payload.Contents == nil {
			input.Model = ""
		}
	}
	record.IsChat = (chat || gemini) && err == nil && input.Model != ""
	// 请求记录与响应分配一起更新，测试可以在接收首块时读到对应的请求。
	s.mu.Lock()
	s.requests = append(s.requests, record)
	index := s.next
	if record.IsChat && index < len(s.script.Responses) {
		s.next++
	}
	s.mu.Unlock()

	if gemini {
		switch {
		case !record.IsChat:
			writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Gemini 请求须包含模型、JSON 请求体及 alt=sse")
		case index == len(s.script.Responses):
			writeGeminiError(w, http.StatusInternalServerError, "INTERNAL", "假模型剧本已用完")
		default:
			s.serveGemini(w, r, s.script.Responses[index])
		}
		return
	}
	switch r.URL.Path {
	case "/v1beta/models":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.listGeminiModels(w)
			return
		}
		w.Header().Set("Allow", "GET, HEAD")
	case "/v1/models":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.listAnthropicModels(w)
			return
		}
		w.Header().Set("Allow", "GET, HEAD")
	case "/models":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.listChatModels(w)
			return
		}
		w.Header().Set("Allow", "GET, HEAD")
	case "/chat/completions", "/responses", "/v1/messages":
		if chat {
			if !record.IsChat {
				if anthropic {
					writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "请求体必须是含 model 的 JSON 对象")
					return
				}
				writeChatError(w, chatError{status: http.StatusBadRequest, message: "请求体必须是含 model 的 JSON 对象", kind: "invalid_request_error", param: "model"})
				return
			}
			if index == len(s.script.Responses) {
				if anthropic {
					writeAnthropicError(w, http.StatusInternalServerError, "api_error", "假模型剧本已用完")
					return
				}
				writeChatError(w, chatError{status: http.StatusInternalServerError, message: "假模型剧本已用完", kind: "server_error", code: "script_exhausted"})
				return
			}
			switch r.URL.Path {
			case "/responses":
				s.serveResponses(w, r, input.Model, index)
			case "/v1/messages":
				s.serveAnthropicMessages(w, r, input.Model, index)
			default:
				s.serveChatCompletion(w, r, input.Model, index)
			}
			return
		}
		w.Header().Set("Allow", "POST")
	default:
		writeChatError(w, chatError{status: http.StatusNotFound, message: "未知的假模型路径", kind: "invalid_request_error"})
		return
	}
	writeChatError(w, chatError{status: http.StatusMethodNotAllowed, message: "假模型不支持此请求方法", kind: "invalid_request_error"})
}
