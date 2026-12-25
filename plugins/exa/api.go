package exa

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	webv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/web/v1"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	searchTool  = "web_search_exa"
	resultCount = 8
)

type exaTransport struct {
	base     http.RoundTripper
	key      string
	shutdown context.Context
}

// MCP SDK 会把非成功状态转换成文本，先按 HTTP 状态保留可操作的错误。
func (t exaTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodDelete && t.shutdown != nil {
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(t.shutdown, cancel)
		defer func() {
			stop()
			cancel()
		}()
		r = r.Clone(ctx)
	}
	if t.key != "" {
		r = r.Clone(r.Context())
		r.Header.Set("x-api-key", t.key)
	}
	res, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	switch res.StatusCode {
	case http.StatusForbidden:
		_ = res.Body.Close()
		return nil, errDirect
	case http.StatusTooManyRequests:
		_ = res.Body.Close()
		return nil, errRateLimit
	}
	return res, nil
}

type searchSession struct {
	*mcp.ClientSession
	numResults bool
	objective  bool
}

func (h *handler) connect(ctx context.Context) (*searchSession, error) {
	for {
		// 持有设置读锁成对读取端点与密钥，避免并发 PUT 更新密钥后将新密钥发往旧端点；
		// 实际网络握手在释放所有锁后执行，不阻塞 GET/PUT /api/exa/settings。
		h.settingsMu.RLock()
		h.mu.Lock()
		if h.session != nil {
			s := h.session
			h.mu.Unlock()
			h.settingsMu.RUnlock()
			return s, nil
		}
		endpoint, gen := h.endpoint, h.generation
		h.mu.Unlock()
		key, err := h.readKey(ctx)
		h.settingsMu.RUnlock()
		if err != nil {
			return nil, err
		}

		candidate, err := h.dial(ctx, endpoint, key)
		if err != nil {
			return nil, err
		}

		h.mu.Lock()
		if h.generation == gen {
			if h.session == nil {
				h.session = candidate
				h.mu.Unlock()
				return candidate, nil
			}
			existing := h.session
			h.mu.Unlock()
			_ = candidate.Close()
			return existing, nil
		}
		h.mu.Unlock()
		_ = candidate.Close()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

func (h *handler) dial(ctx context.Context, endpoint, key string) (*searchSession, error) {
	client := *h.client
	client.Transport = exaTransport{base: client.Transport, key: key, shutdown: h.shutdown}
	transport := &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &client, DisableStandaloneSSE: true, MaxRetries: -1}
	// 使用带 initialize 握手的有状态协议，复用发现的工具参数。
	session, err := h.mcp.Connect(ctx, transport, &mcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		return nil, err
	}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			_ = session.Close()
			return nil, err
		}
		if tool.Name != searchTool {
			continue
		}
		schema, _ := tool.InputSchema.(map[string]any)
		fields, _ := schema["properties"].(map[string]any)
		if fields["query"] == nil {
			break
		}
		return &searchSession{ClientSession: session, numResults: fields["numResults"] != nil, objective: fields["objective"] != nil}, nil
	}
	_ = session.Close()
	return nil, errSearch
}

func (h *handler) Search(ctx context.Context, req *webv1.SearchRequest) (*webv1.SearchResponse, error) {
	if strings.TrimSpace(req.GetQuery()) == "" {
		return nil, errQuery
	}
	for range 2 {
		s, err := h.connect(ctx)
		if err == nil {
			var response *webv1.SearchResponse
			response, err = s.search(ctx, req.GetQuery())
			if err == nil {
				return response, nil
			}
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if failure := searchError(err); failure != errDisconnected {
			return nil, failure
		}
		if s != nil {
			h.mu.Lock()
			if h.session == s {
				h.session = nil
			}
			h.mu.Unlock()
			_ = s.Close()
		}
	}
	return nil, errDisconnected
}

func (s *searchSession) search(ctx context.Context, query string) (*webv1.SearchResponse, error) {
	args := map[string]any{"query": query}
	if s.numResults {
		args["numResults"] = resultCount
	}
	if s.objective {
		args["objective"] = query
	}
	result, err := s.CallTool(ctx, &mcp.CallToolParams{Name: searchTool, Arguments: args})
	if err != nil {
		return nil, err
	}
	var texts []string
	for _, content := range result.Content {
		if part, ok := content.(*mcp.TextContent); ok {
			texts = append(texts, part.Text)
		}
	}
	if len(texts) == 0 {
		return nil, errSearch
	}
	text := strings.Join(texts, "\n")
	// Exa 也可能在 HTTP 200 的 MCP 工具错误中说明限额，不把原始报文交给模型。
	if result.IsError {
		return nil, providerError(0, text)
	}
	return parseResults(text), nil
}

// JSON-RPC 错误和工具错误可能包含请求原文，仅提取分类，不透传上游消息。
func providerError(code int64, message string) error {
	switch code {
	case http.StatusForbidden:
		return errDirect
	case http.StatusTooManyRequests:
		return errRateLimit
	}
	message = strings.ToLower(message)
	switch {
	case strings.Contains(message, "403") || strings.Contains(message, "forbidden"):
		return errDirect
	case strings.Contains(message, "429") || strings.Contains(message, "rate limit") || strings.Contains(message, "rate-limit"):
		return errRateLimit
	default:
		return errSearch
	}
}

func searchError(err error) error {
	if errors.Is(err, errDirect) {
		return errDirect
	}
	if errors.Is(err, errRateLimit) {
		return errRateLimit
	}
	// SDK 的传输错误链也可能包含 JSON-RPC 标记，只有识别到访问限制才提前返回。
	if rpc, ok := errors.AsType[*jsonrpc.Error](err); ok {
		if failure := providerError(rpc.Code, rpc.Message); failure != errSearch {
			return failure
		}
	}
	if errors.Is(err, mcp.ErrConnectionClosed) || errors.Is(err, mcp.ErrSessionMissing) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return errDisconnected
	}
	return errSearch
}

func parseResults(text string) *webv1.SearchResponse {
	var results []*webv1.SearchResult
	for _, block := range strings.Split("\n"+strings.ReplaceAll(text, "\r\n", "\n"), "\nTitle:")[1:] {
		title, rest, _ := strings.Cut(block, "\n")
		_, rest, _ = strings.Cut("\n"+rest, "\nURL:")
		address, rest, _ := strings.Cut(rest, "\n")
		_, highlights, found := strings.Cut("\n"+rest, "\nHighlights:")
		if !found || strings.TrimSpace(address) == "" {
			return &webv1.SearchResponse{RawText: text}
		}
		results = append(results, &webv1.SearchResult{Title: strings.TrimSpace(title), Url: strings.TrimSpace(address), Highlights: strings.TrimSpace(highlights)})
	}
	if len(results) == 0 {
		return &webv1.SearchResponse{RawText: text}
	}
	return &webv1.SearchResponse{Results: results}
}
