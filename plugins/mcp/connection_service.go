package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/types/known/structpb"
)

var errToolChanged = errors.New("MCP 工具定义已变化，请重连后重新审批")

const (
	callTimeout  = 60 * time.Second
	listDebounce = 300 * time.Millisecond
	listCooldown = 5 * time.Second
	// MCP 在一条 JSON 消息中携带文本和 base64 图片，进入 gRPC 前再逐项拆帧。
	maxMessageBytes = (65 << 20) + maxImages*((maxImageBytes+2)/3*4)
)

type authenticatedTransport struct {
	base   http.RoundTripper
	bundle storedCredentials
}

func (t authenticatedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.bundle.Origin == "" || canonicalOrigin(r.URL) != t.bundle.Origin {
		if r.Body != nil {
			_ = r.Body.Close()
		}
		return nil, errCredentials
	}
	auth := t.bundle.Auth
	req := r.Clone(r.Context())
	if auth.Token != "" {
		req.Header.Set("Authorization", "Bearer "+auth.Token)
	}
	for k, v := range auth.Headers {
		req.Header.Set(k, v)
	}
	return t.base.RoundTrip(req)
}

func checkRedirect(req *http.Request, via []*http.Request) error {
	first := via[0]
	code := req.Response.StatusCode
	origin := canonicalOrigin(first.URL)
	if len(via) > 5 || code != 307 && code != 308 || req.Method != first.Method || origin == "" || canonicalOrigin(req.URL) != origin {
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

func (h *handler) run(s *server, bundle storedCredentials) {
	defer close(s.done)
	defer s.cancel()
	changed := make(chan struct{}, 1)
	client := protocol.NewClient(&protocol.Implementation{Name: "qisheng", Version: "1"}, &protocol.ClientOptions{
		// 多轮补充参数也不能在同一次审批下重发调用。
		MultiRoundTrip: &protocol.MultiRoundTripOptions{Disabled: true},
		Logger:         slog.New(slog.DiscardHandler),
		ToolListChangedHandler: func(context.Context, *protocol.ToolListChangedRequest) {
			select {
			case changed <- struct{}{}:
			default:
			}
		},
	})
	// SDK 在 CallTool 内识别 HeaderMismatch 后会重新列工具并重发。发送中间件
	// 先将该响应转为本地错误，不把可重试的协议错误交回 SDK。
	client.AddSendingMiddleware(func(next protocol.MethodHandler) protocol.MethodHandler {
		return func(ctx context.Context, method string, req protocol.Request) (protocol.Result, error) {
			res, err := next(ctx, method, req)
			var wire *jsonrpc.Error
			if method == "tools/call" && errors.As(err, &wire) && wire.Code == protocol.CodeHeaderMismatch {
				return nil, errToolChanged
			}
			return res, err
		}
	})
	var transport protocol.Transport
	var shutdown func()
	if endpoint := s.info.Config.Url; endpoint != "" {
		httpClient := &http.Client{Transport: authenticatedTransport{h.client.Transport, bundle}, CheckRedirect: checkRedirect}
		if bundle.Auth.Query != "" {
			endpoint += "?" + bundle.Auth.Query
		}
		transport = &protocol.StreamableClientTransport{Endpoint: endpoint, HTTPClient: httpClient, MaxEventSize: maxMessageBytes}
	} else {
		stdio, closeProcess, err := h.startStdio(s, bundle.Auth.SecretEnv)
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
	// 一次批准只对当前连接有效。同一连接的目录刷新复用代次，重连时即使工具完全相同也要重新批准。
	sessionGen := rand.Text()
	if !h.syncTools(s, session, sessionGen) {
		h.failed(s, "无法获取工具列表，请重连")
		return
	}
	closed := make(chan struct{})
	go func() { _ = session.Wait(); close(closed) }()
	timer := time.NewTimer(listDebounce)
	timer.Stop()
	defer timer.Stop()
	var cooling, pending bool
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-closed:
			h.failed(s, "连接已断开，请重连")
			return
		case <-changed:
			pending = true
			if !cooling {
				timer.Reset(listDebounce)
			}
		case <-timer.C:
			cooling = false
			if !pending {
				continue
			}
			pending = false
			if !h.syncTools(s, session, sessionGen) {
				// 失败时一次性确定截止时间。冷却期间只合并通知，不重置计时器。
				cooling = true
				timer.Reset(listCooldown)
				h.mu.Lock()
				s.info.Error = "同步失败，已保留上次的工具列表"
				h.mu.Unlock()
			}
		}
	}
}

func (h *handler) syncTools(s *server, session *protocol.ClientSession, sessionGen string) bool {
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
		d := &toolsv1.ToolDefinition{Name: t.Name, Description: t.Description, InputSchema: schema,
			RiskLevel: level, ConcurrencySafe: level == toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY, McpServerId: s.info.Id, McpServerName: s.info.Config.Name}
		// 分级映射会丢掉 title、openWorldHint 等信息。原始定义与映射结果一同参与版本计算。
		encoded, err := json.Marshal(struct {
			SessionGen string
			Tool       *protocol.Tool
			Definition *toolsv1.ToolDefinition
		}{sessionGen, t, d})
		if err != nil {
			h.logger.WarnContext(ctx, "跳过无法编码的 MCP 工具定义", "server_id", s.info.Id)
			continue
		}
		d.McpDefinitionVersion = fmt.Sprintf("%x", sha256.Sum256(encoded))
		defs = append(defs, d)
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
