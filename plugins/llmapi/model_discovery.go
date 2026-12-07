package llmapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/Mr-zj388/qisheng/sdk/egress"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

const (
	discoveryTimeout  = 10 * time.Second
	maxModelListBytes = 8 << 20
	proxyAuthMessage  = "代理要求认证，请检查网络设置中的代理凭据"
)

func (h *handler) ListRemoteModels(ctx context.Context, request *modelsv1.ListRemoteModelsRequest) (*modelsv1.ListRemoteModelsResponse, error) {
	provider := request.GetProvider()
	switch provider.GetConfig().GetProtocol() {
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI:
		return h.listGeminiModels(ctx, provider)
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES:
		return h.listAnthropicModels(ctx, provider, false)
	default:
		return h.listChatModels(ctx, provider)
	}
}

func (h *handler) TestConnection(ctx context.Context, request *modelsv1.TestConnectionRequest) (*modelsv1.TestConnectionResponse, error) {
	provider := request.GetProvider()
	protocol := provider.GetConfig().GetProtocol()
	switch protocol {
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI:
		ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
		defer cancel()
		_, failure, err := h.geminiModelsPage(ctx, provider, "")
		return &modelsv1.TestConnectionResponse{Error: failure}, err
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES:
		result, err := h.listAnthropicModels(ctx, provider, true)
		return &modelsv1.TestConnectionResponse{Error: result.GetError()}, err
	}
	// OpenRouter 的模型列表允许匿名读取，账号接口才能检验 API Key。
	if (protocol == modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS || protocol == modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES) &&
		provider.GetConfig().GetBaseUrl() == "https://openrouter.ai/api/v1" {
		ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
		defer cancel()
		response, failure, err := h.discoveryRequest(ctx, provider, provider.GetConfig().GetBaseUrl()+"/key")
		if response != nil {
			defer func() { _ = response.Body.Close() }()
			var payload struct{ Data *struct{ Label string } }
			if json.NewDecoder(io.LimitReader(response.Body, maxModelListBytes)).Decode(&payload) != nil || payload.Data == nil {
				failure = invalidDiscoveryAddress()
			}
		}
		return &modelsv1.TestConnectionResponse{Error: failure}, err
	}
	result, err := h.listChatModels(ctx, provider)
	return &modelsv1.TestConnectionResponse{Error: result.GetError()}, err
}

func (h *handler) listChatModels(ctx context.Context, provider *modelsv1.ProviderCredentials) (*modelsv1.ListRemoteModelsResponse, error) {
	switch provider.GetConfig().GetProtocol() {
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES:
	default:
		return &modelsv1.ListRemoteModelsResponse{Error: invalidDiscoveryAddress()}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	response, failure, err := h.discoveryRequest(ctx, provider, provider.GetConfig().GetBaseUrl()+"/models")
	if failure != nil || err != nil {
		return &modelsv1.ListRemoteModelsResponse{Error: failure}, err
	}
	defer func() { _ = response.Body.Close() }()
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	body := &io.LimitedReader{R: response.Body, N: maxModelListBytes + 1}
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(&payload); err != nil {
		if ctx.Err() != nil {
			return &modelsv1.ListRemoteModelsResponse{Error: transportFailure(ctx, err, false).GetError()}, nil
		}
		return &modelsv1.ListRemoteModelsResponse{Error: invalidDiscoveryAddress()}, nil
	}
	// 排除 HTML、无模型列表字段的 JSON 和超出上限的响应。
	if decoder.Decode(new(json.RawMessage)) != io.EOF || body.N <= 0 || payload.Data == nil {
		return &modelsv1.ListRemoteModelsResponse{Error: invalidDiscoveryAddress()}, nil
	}
	result := &modelsv1.ListRemoteModelsResponse{}
	seen := make(map[string]bool)
	for _, entry := range payload.Data {
		id := entry.ID
		if id == "" || len(id) > 256 || strings.ContainsFunc(id, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		}) || seen[id] {
			continue
		}
		seen[id] = true
		result.Models = append(result.Models, &modelsv1.Model{
			Ref: &commonv1.ModelRef{ModelId: id, ProviderId: provider.GetConfig().GetId()}, Name: id,
		})
	}
	return result, nil
}

func (h *handler) discoveryRequest(ctx context.Context, provider *modelsv1.ProviderCredentials, endpoint string) (*http.Response, *commonv1.RunError, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil || req.URL.Hostname() == "" {
		return nil, invalidDiscoveryAddress(), nil
	}
	anthropic := provider.GetConfig().GetProtocol() == modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES
	// 与会话共用前缀的列表沿用协议认证，厂商通用列表使用 Bearer。
	if anthropic && strings.HasPrefix(endpoint, provider.GetConfig().GetBaseUrl()+"/") {
		setAnthropicHeaders(req, provider)
	} else {
		setProviderHeaders(req, provider)
	}
	req.Header.Set("Accept", "application/json")
	response, err := h.client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, nil, ctx.Err()
		}
		failure := transportFailure(ctx, err, false).GetError()
		switch {
		case errors.Is(err, egress.ErrProxyAuthRequired):
			failure.Message = proxyAuthMessage
		case errors.Is(err, egress.ErrProxyUnavailable):
			failure.Message = "无法连接代理，请检查网络设置中的代理地址和端口"
		case errors.As(err, new(*net.DNSError)):
			failure.Message = "无法解析模型服务地址，请检查域名"
		default:
			failure.Message += "，请检查服务地址和网络"
		}
		return nil, failure, nil
	}
	if response.StatusCode == http.StatusOK {
		return response, nil, nil
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusProxyAuthRequired:
		failure := modelFailure(commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR, false).GetError()
		failure.Message = proxyAuthMessage
		return nil, failure, nil
	case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusMovedPermanently, http.StatusFound,
		http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return nil, invalidDiscoveryAddress(), nil
	}
	switch provider.GetConfig().GetProtocol() {
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI:
		return nil, classifyGeminiResponse(ctx, response).GetError(), nil
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES:
		return nil, classifyAnthropicResponse(response).GetError(), nil
	}
	return nil, classifyResponse(response).GetError(), nil
}

func invalidDiscoveryAddress() *commonv1.RunError {
	failure := modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false).GetError()
	failure.Message = "模型服务地址有误或未提供模型列表接口，请检查地址和 API 路径"
	return failure
}

func setProviderHeaders(request *http.Request, provider *modelsv1.ProviderCredentials) {
	for name, value := range provider.GetConfig().GetHeaders() {
		request.Header.Set(name, value)
	}
	if key := provider.GetApiKey(); key != "" {
		if provider.GetConfig().GetProtocol() == modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI {
			request.Header.Set("x-goog-api-key", key)
		} else {
			request.Header.Set("Authorization", "Bearer "+key)
		}
	}
}
