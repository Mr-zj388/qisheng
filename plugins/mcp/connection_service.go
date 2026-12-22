package mcp

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	callTimeout  = 60 * time.Second
	listDebounce = 300 * time.Millisecond
	listCooldown = 5 * time.Second
	// MCP 在一条 JSON 消息中携带文本和 base64 图片，进入 gRPC 前再逐项拆帧。
	maxMessageBytes = (65 << 20) + maxImages*((maxImageBytes+2)/3*4)
)

type authenticatedTransport struct {
	base http.RoundTripper
	auth *mcpv1.Credentials
}

func (t authenticatedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	if t.auth.Token != "" {
		req.Header.Set("Authorization", "Bearer "+t.auth.Token)
	}
	for k, v := range t.auth.Headers {
		req.Header.Set(k, v)
	}
	return t.base.RoundTrip(req)
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	first := via[0]
	code := req.Response.StatusCode
	if len(via) > 5 || code != 307 && code != 308 || req.Method != first.Method || req.URL.User != nil || !sameOrigin(req.URL, first.URL) {
		return http.ErrUseLastResponse
	}
	return nil
}

func (h *handler) failed(s *server, message string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s.info.State = mcpv1.ConnectionState_CONNECTION_STATE_FAILED
	s.info.Error = message
	s.info.Tools = nil
	s.tools = nil
	s.session = nil
}

func (h *handler) run(s *server, auth *mcpv1.Credentials) {
	defer close(s.done)
	defer s.cancel()
	changed := make(chan struct{}, 1)
	client := protocol.NewClient(&protocol.Implementation{Name: "qisheng", Version: "1"}, &protocol.ClientOptions{
		Logger: slog.New(slog.DiscardHandler),
		ToolListChangedHandler: func(context.Context, *protocol.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	var transport protocol.Transport
	var shutdown func()
	if endpoint := s.info.Config.Url; endpoint != "" {
		httpClient := &http.Client{Transport: authenticatedTransport{h.client.Transport, auth}, CheckRedirect: checkRedirect}
		if auth.Query != "" {
			endpoint += "?" + auth.Query
		}
		transport = &protocol.StreamableClientTransport{Endpoint: endpoint, HTTPClient: httpClient, MaxEventSize: maxMessageBytes}
	} else {
		stdio, closeProcess, err := h.startStdio(s, auth.SecretEnv)
		if err != nil {
			h.logger.WarnContext(s.ctx, "启动 MCP 子进程失败", "server_id", s.info.Id)
			h.failed(s, "无法启动本机程序，请检查命令和工作目录")
			return
		}
		shutdown = closeProcess
		transport = stdio
	}
	ctx, cancel := context.WithTimeout(s.ctx, callTimeout)
	session, err := client.Connect(ctx, transport, nil)
	cancel()
	defer func() {
		if shutdown != nil {
			shutdown()
		}
		if session != nil {
			_ = session.Close()
		}
	}()
	if err != nil {
		h.failed(s, "连接失败，请检查服务配置和凭据")
		return
	}
	if !h.syncTools(s, session) {
		h.failed(s, "无法获取工具列表，请重连")
		return
	}
	closed := make(chan struct{})
	go func() { _ = session.Wait(); close(closed) }()
	timer := time.NewTimer(listDebounce)
	timer.Stop()
	defer timer.Stop()
	var retryAfter time.Time
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-closed:
			h.failed(s, "连接已断开，请重连")
			return
		case <-changed:
			timer.Reset(max(listDebounce, time.Until(retryAfter)))
		case <-timer.C:
			if !h.syncTools(s, session) {
				retryAfter = time.Now().Add(listCooldown)
				h.mu.Lock()
				s.info.Error = "同步失败，已保留上次的工具列表"
				h.mu.Unlock()
			}
		}
	}
}

func (h *handler) syncTools(s *server, session *protocol.ClientSession) bool {
	ctx, cancel := context.WithTimeout(s.ctx, callTimeout)
	defer cancel()
	var defs []*toolsv1.ToolDefinition
	var previews []*mcpv1.ToolPreview
	for t, err := range session.Tools(ctx, nil) {
		if err != nil {
			return false
		}
		fields, ok := t.InputSchema.(map[string]any)
		schema, err := structpb.NewStruct(fields)
		if !ok || err != nil || strings.TrimSpace(t.Name) == "" {
			h.logger.WarnContext(ctx, "跳过定义无效的 MCP 工具", "server_id", s.info.Id)
			continue
		}
		level := toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_DANGEROUS
		if a := t.Annotations; a != nil {
			switch {
			case a.DestructiveHint != nil && *a.DestructiveHint:
			case a.ReadOnlyHint:
				level = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY
			case a.DestructiveHint != nil:
				level = toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE
			}
		}
		defs = append(defs, &toolsv1.ToolDefinition{Name: t.Name, Description: t.Description, InputSchema: schema,
			RiskLevel: level, ConcurrencySafe: level == toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY, McpServerId: s.info.Id, McpServerName: s.info.Config.Name})
		previews = append(previews, &mcpv1.ToolPreview{Name: t.Name, RiskLevel: level})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s.session = session
	s.tools = defs
	s.info.State = mcpv1.ConnectionState_CONNECTION_STATE_CONNECTED
	s.info.Tools = previews
	s.info.Error = ""
	return true
}
