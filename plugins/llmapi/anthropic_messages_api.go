package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const anthropicVersion = "2026-10-21"

var errAnthropicContent = errors.New("此对话条目无法以 Anthropic Messages 发送")

// 智谱在 HTTP 200 中也能报告凭据缺失。
type anthropicAuthEnvelope struct {
	Code json.RawMessage `json:"code"`
}

func (e anthropicAuthEnvelope) authenticationFailed() bool {
	code := string(e.Code)
	return code == "1001" || code == `"1001"`
}

var anthropicOptionsSchema = &structpb.Struct{Fields: map[string]*structpb.Value{
	"type": structpb.NewStringValue("object"),
	"properties": structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{
		"forceAdaptiveThinking": structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{
			"type": structpb.NewStringValue("boolean"), "default": structpb.NewBoolValue(false),
			"description": structpb.NewStringValue("强制使用自适应思考和 output_config.effort"),
		}}),
		"allowEmptySignature": structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{
			"type": structpb.NewStringValue("boolean"), "default": structpb.NewBoolValue(false),
			"description": structpb.NewStringValue("允许回传空签名的思考块"),
		}}),
	}}),
}}

type anthropicRequest struct {
	Model        string             `json:"model"`
	Messages     []anthropicMessage `json:"messages"`
	System       string             `json:"system,omitempty"`
	MaxTokens    int32              `json:"max_tokens"`
	Stream       bool               `json:"stream"`
	Thinking     *anthropicThinking `json:"thinking,omitempty"`
	OutputConfig *anthropicEffort   `json:"output_config,omitempty"`
}

type anthropicThinking struct {
	Type    string `json:"type"`
	Budget  int32  `json:"budget_tokens,omitempty"`
	Display string `json:"display,omitempty"`
}

type anthropicEffort struct {
	Effort string `json:"effort"`
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentParam `json:"content"`
}

type anthropicContentParam struct {
	Type      string  `json:"type"`
	Text      string  `json:"text,omitempty"`
	Thinking  *string `json:"thinking,omitempty"`
	Signature *string `json:"signature,omitempty"`
	Data      string  `json:"data,omitempty"`
}

// 思考与加密块共用专有数据字段，类型用来区分两种回传格式。
type anthropicThinkingData struct {
	Type      string `json:"type"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
	Pending   bool   `json:"pending,omitempty"`
}

func decodeAnthropicThinkingData(data []byte) anthropicThinkingData {
	var signature strings.Builder
	var replay anthropicThinkingData
	for line := range bytes.SplitSeq(bytes.TrimSpace(data), []byte{'\n'}) {
		var part anthropicThinkingData
		if json.Unmarshal(line, &part) != nil {
			return anthropicThinkingData{}
		}
		signature.WriteString(part.Signature)
		replay = part
	}
	if !replay.Pending {
		replay.Signature = signature.String()
	} else {
		replay.Signature = ""
	}
	return replay
}

func (h *handler) anthropicMessages(ctx context.Context, request *modelsv1.ProviderChatRequest, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	provider, chat := request.GetProvider(), request.GetChat()
	compat := request.GetModel().GetCompatibility()
	messages, err := anthropicHistory(chat, compat.GetFields()["allowEmptySignature"].GetBoolValue())
	if err != nil {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	input := anthropicRequest{
		Model: chat.GetModel().GetModelId(), System: chat.GetSystemPrompt(),
		Messages: messages, Stream: true, MaxTokens: chat.GetMaxOutputTokens(),
	}
	if input.MaxTokens <= 0 || !applyAnthropicThinking(&input, request) {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	body, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost,
		provider.GetConfig().GetBaseUrl()+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	setAnthropicHeaders(req, provider)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	timer := time.AfterFunc(modelIdleTimeout, func() { cancel(context.DeadlineExceeded) })
	defer timer.Stop()
	response, err := h.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return transportFailure(requestCtx, err, false), nil
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return classifyAnthropicResponse(response), nil
	}
	mediaType, _, _ := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if mediaType == "application/json" {
		var envelope anthropicAuthEnvelope
		err := json.NewDecoder(io.LimitReader(response.Body, maxUpstreamErrorBytes)).Decode(&envelope)
		if err == nil && envelope.authenticationFailed() {
			return modelFailure(commonv1.ModelErrorCode_MODEL_AUTH_FAILED, false), nil
		}
		return transportFailure(requestCtx, err, false), nil
	}
	if mediaType != "text/event-stream" {
		return transportFailure(requestCtx, nil, false), nil
	}
	return readAnthropicStream(requestCtx, response, chat.GetModel(), timer, send)
}

func setAnthropicHeaders(request *http.Request, provider *modelsv1.ProviderCredentials) {
	request.Header.Set("anthropic-version", anthropicVersion)
	for name, value := range provider.GetConfig().GetHeaders() {
		request.Header.Set(name, value)
	}
	if key := provider.GetApiKey(); key != "" {
		request.Header.Set("x-api-key", key)
		// Kimi 和智谱的官方兼容接口使用 Bearer 认证。
		if isAnthropicEffortOnly(provider.GetConfig().GetBaseUrl()) {
			request.Header.Set("Authorization", "Bearer "+key)
		}
	}
}

func isAnthropicEffortOnly(baseURL string) bool {
	switch baseURL {
	case "https://api.moonshot.cn/anthropic", "https://api.moonshot.ai/anthropic", "https://open.bigmodel.cn/api/anthropic":
		return true
	default:
		return false
	}
}

func applyAnthropicThinking(input *anthropicRequest, request *modelsv1.ProviderChatRequest) bool {
	level := request.GetChat().GetThinkingLevel()
	baseURL := request.GetProvider().GetConfig().GetBaseUrl()
	forceAdaptive := request.GetModel().GetCompatibility().GetFields()["forceAdaptiveThinking"].GetBoolValue()
	if level == "" {
		// Claude 5 系列默认省略思考文本。显式请求摘要，保留模型默认 effort。
		if strings.HasPrefix(input.Model, "claude-") && forceAdaptive {
			input.Thinking = &anthropicThinking{Type: "adaptive", Display: "summarized"}
		}
		return true
	}
	if !forceAdaptive && isAnthropicEffortOnly(baseURL) {
		switch level {
		case "low", "high", "max":
			input.OutputConfig = &anthropicEffort{Effort: level}
			return true
		default:
			return false
		}
	}
	if level == "none" {
		input.Thinking = &anthropicThinking{Type: "disabled"}
		return true
	}
	if forceAdaptive {
		if level == "minimal" {
			level = "low"
		}
		switch level {
		case "low", "medium", "high", "xhigh", "max":
		default:
			return false
		}
		input.Thinking = &anthropicThinking{Type: "adaptive"}
		if strings.HasPrefix(input.Model, "claude-") {
			input.Thinking.Display = "summarized"
		}
		input.OutputConfig = &anthropicEffort{Effort: level}
		return true
	}
	// pi-ai 的默认预算，固定上限内给回答预留 1024 tokens。
	var budget int32
	switch level {
	case "minimal", "enabled":
		budget = 1024
	case "low":
		budget = 2048
	case "medium":
		budget = 8192
	case "high", "xhigh", "max":
		budget = 16384
	default:
		return false
	}
	budget = min(budget, input.MaxTokens-1024)
	if budget < 1024 {
		return false
	}
	input.Thinking = &anthropicThinking{Type: "enabled", Budget: budget}
	return true
}

func anthropicHistory(chat *modelsv1.ChatRequest, allowEmptySignature bool) ([]anthropicMessage, error) {
	messages := make([]anthropicMessage, 0, len(chat.GetItems()))
	for _, item := range chat.GetItems() {
		role, blocks, err := anthropicHistoryItem(item, chat.GetModel(), allowEmptySignature)
		if err != nil {
			return nil, err
		}
		if len(blocks) == 0 {
			continue
		}
		// 同一回答的思考和文本条目构成一个 assistant 消息，保留内容顺序。
		if last := len(messages) - 1; last >= 0 && messages[last].Role == role {
			messages[last].Content = append(messages[last].Content, blocks...)
		} else {
			messages = append(messages, anthropicMessage{Role: role, Content: blocks})
		}
	}
	return messages, nil
}

func anthropicHistoryItem(item *commonv1.ConversationItem, model *commonv1.ModelRef, allowEmptySignature bool) (string, []anthropicContentParam, error) {
	var role string
	var blocks []anthropicContentParam
	switch {
	case item.GetMessage() != nil:
		switch item.GetMessage().GetRole() {
		case commonv1.MessageRole_MESSAGE_ROLE_USER:
			role = "user"
		case commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT:
			role = "assistant"
		default:
			return "", nil, errAnthropicContent
		}
		var content strings.Builder
		for _, part := range item.GetMessage().GetContent() {
			if part.GetText() == nil {
				return "", nil, errAnthropicContent
			}
			content.WriteString(part.GetText().GetText())
		}
		if text := content.String(); strings.TrimSpace(text) != "" {
			blocks = append(blocks, anthropicContentParam{Type: "text", Text: text})
		}
	case item.GetThinking() != nil:
		if !proto.Equal(item.GetModel(), model) {
			return "", nil, nil
		}
		thinking := item.GetThinking().GetText()
		data := item.GetProviderData()
		var signature string
		if data != nil && proto.Equal(data.GetModel(), model) {
			opaque := decodeAnthropicThinkingData(data.GetData())
			switch {
			case opaque.Type == "redacted_thinking" && opaque.Data != "":
				return "assistant", []anthropicContentParam{{Type: opaque.Type, Data: opaque.Data}}, nil
			case opaque.Type == "thinking":
				signature = opaque.Signature
			}
		}
		role = "assistant"
		hasText := strings.TrimSpace(thinking) != ""
		// 缺少签名的历史思考（例如中途停止）按 pi-ai 降为文本。
		if signature != "" || allowEmptySignature && hasText {
			blocks = append(blocks, anthropicContentParam{Type: "thinking", Thinking: &thinking, Signature: &signature})
		} else if hasText {
			blocks = append(blocks, anthropicContentParam{Type: "text", Text: thinking})
		}
	case item.GetToolCall() != nil || item.GetToolResult() != nil:
		return "", nil, errAnthropicContent
	}
	return role, blocks, nil
}
