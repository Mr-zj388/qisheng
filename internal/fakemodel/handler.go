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
	purpose  requestPurpose
}

type requestPurpose uint8

const (
	conversationRequest requestPurpose = iota
	titleRequest
	compactionRequest
)

// Server 按收到完整聊天请求的顺序分配响应。流的播放可以并行进行。
type Server struct {
	script Script
	wait   func(context.Context, time.Duration) error
	gates  map[string]*gate

	mu             sync.Mutex
	requests       []Request
	next           int
	nextTitle      int
	nextCompaction int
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
	for _, responses := range [][]Response{snapshot.Responses, snapshot.TitleResponses, snapshot.CompactionResponses} {
		for _, response := range responses {
			for _, chunk := range response.Chunks {
				if name := chunk.BeforeGate; name != "" && gates[name] == nil {
					gates[name] = &gate{open: make(chan struct{})}
				}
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

// Requests 返回普通请求快照。Path 是包括查询串的请求目标。
func (s *Server) Requests() []Request {
	return s.requestSnapshots(conversationRequest)
}

// TitleRequests 返回已收到的标题请求快照。
func (s *Server) TitleRequests() []Request {
	return s.requestSnapshots(titleRequest)
}

// CompactionRequests 返回已收到的压缩请求快照。
func (s *Server) CompactionRequests() []Request {
	return s.requestSnapshots(compactionRequest)
}

func (s *Server) requestSnapshots(purpose requestPurpose) []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	var requests []Request
	for _, request := range s.requests {
		if request.purpose != purpose {
			continue
		}
		request.Header = request.Header.Clone()
		request.Body = slices.Clone(request.Body)
		if snapshot := request.Snapshot; snapshot != nil {
			request.Snapshot = new(*snapshot)
		}
		requests = append(requests, request)
	}
	return requests
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	chat := (path == "/chat/completions" || path == "/responses" || path == "/v1/messages") && r.Method == http.MethodPost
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

	var input modelRequest
	if chat || gemini {
		err = json.Unmarshal(body, &input)
	}
	if gemini {
		input.Model = geminiModel
		if r.URL.Query().Get("alt") != "sse" || input.Contents == nil {
			input.Model = ""
		}
	}
	record.IsChat = (chat || gemini) && err == nil && input.Model != ""
	if record.IsChat {
		switch {
		case input.requestsTitle(path, gemini):
			record.purpose = titleRequest
		case input.requestsCompaction(path, gemini):
			record.purpose = compactionRequest
		}
	}
	response, index, available := s.recordRequest(record)

	if gemini {
		switch {
		case !record.IsChat:
			writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "Gemini 请求须包含模型、JSON 请求体及 alt=sse")
		case !available:
			writeGeminiError(w, http.StatusInternalServerError, "INTERNAL", "假模型剧本已用完")
		default:
			s.serveGemini(w, r, response)
		}
		return
	}
	switch path {
	case "/v1beta/models":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.listGeminiModels(w)
			return
		}
		w.Header().Set("Allow", "GET, HEAD")
	case "/models":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.listChatModels(w)
			return
		}
		w.Header().Set("Allow", "GET, HEAD")
	case "/v1/models":
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			s.listAnthropicModels(w)
			return
		}
		w.Header().Set("Allow", "GET, HEAD")
	case "/v1/messages":
		if chat {
			switch {
			case !record.IsChat:
				writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "请求体必须是含 model 的 JSON 对象")
			case !available:
				writeAnthropicError(w, http.StatusInternalServerError, "api_error", "假模型剧本已用完")
			default:
				s.serveAnthropicMessages(w, r, input.Model, index, response)
			}
			return
		}
		w.Header().Set("Allow", "POST")
	case "/chat/completions", "/responses":
		if chat {
			if !record.IsChat {
				writeChatError(w, chatError{status: http.StatusBadRequest, message: "请求体必须是含 model 的 JSON 对象", kind: "invalid_request_error", param: "model"})
				return
			}
			if !available {
				writeChatError(w, chatError{status: http.StatusInternalServerError, message: "假模型剧本已用完", kind: "server_error", code: "script_exhausted"})
				return
			}
			if path == "/responses" {
				s.serveResponses(w, r, input.Model, index, response)
			} else {
				if window := s.script.ChatContextWindowTokens; window > 0 && exceedsChatWindow(body, window) {
					writeChatFault(w, Fault{Kind: FaultContextOverflow})
					return
				}
				s.serveChatCompletion(w, r, input.Model, index, response)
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

// recordRequest 在一个锁内记录请求并分配对应队列的响应。
func (s *Server) recordRequest(record Request) (Response, int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, record)
	if !record.IsChat {
		return Response{}, 0, false
	}
	switch record.purpose {
	case titleRequest:
		next := s.nextTitle
		s.nextTitle++
		index := len(s.script.Responses) + next
		if next < len(s.script.TitleResponses) {
			response := s.script.TitleResponses[next]
			if response.FinishReason == "" {
				response.FinishReason = "stop"
			}
			return response, index, true
		}
		return Response{Chunks: []Chunk{{Text: "测试会话标题"}}, FinishReason: "stop"}, index, true
	case compactionRequest:
		next := s.nextCompaction
		if next >= len(s.script.CompactionResponses) {
			return Response{}, 0, false
		}
		s.nextCompaction++
		response := s.script.CompactionResponses[next]
		if response.FinishReason == "" {
			response.FinishReason = "stop"
		}
		return response, len(s.script.Responses) + len(s.script.TitleResponses) + next, true
	}
	if s.next == len(s.script.Responses) {
		return Response{}, 0, false
	}
	index := s.next
	s.next++
	return s.script.Responses[index], index, true
}
