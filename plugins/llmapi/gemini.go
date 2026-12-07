package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/proto"
)

var geminiModelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,255}$`)

type geminiPart struct {
	Text      *string `json:"text,omitempty"`
	Thought   bool    `json:"thought,omitempty"`
	Signature string  `json:"thoughtSignature,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiThinkingConfig struct {
	IncludeThoughts bool   `json:"includeThoughts"`
	Level           string `json:"thinkingLevel,omitempty"`
	Budget          int    `json:"thinkingBudget,omitempty"`
}

func (h *handler) chatGemini(ctx context.Context, request *modelsv1.ProviderChatRequest, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	provider, chat := request.GetProvider(), request.GetChat()
	modelID := strings.TrimPrefix(chat.GetModel().GetModelId(), "models/")
	if !geminiModelID.MatchString(modelID) {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	thinking, ok := geminiThinking(modelID, chat.GetThinkingLevel())
	history, validHistory := geminiHistory(chat)
	if !ok || !validHistory {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	var payload struct {
		Contents          []geminiContent `json:"contents"`
		SystemInstruction *geminiContent  `json:"systemInstruction,omitempty"`
		GenerationConfig  struct {
			MaxOutputTokens int32                 `json:"maxOutputTokens,omitempty"`
			ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
		} `json:"generationConfig"`
	}
	payload.Contents = history
	if prompt := chat.GetSystemPrompt(); prompt != "" {
		payload.SystemInstruction = &geminiContent{Parts: []geminiPart{{Text: &prompt}}}
	}
	payload.GenerationConfig.MaxOutputTokens = chat.GetMaxOutputTokens()
	payload.GenerationConfig.ThinkingConfig = thinking
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	requestCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost,
		provider.GetConfig().GetBaseUrl()+"/models/"+modelID+":streamGenerateContent?alt=sse", bytes.NewReader(body))
	if err != nil {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	setProviderHeaders(req, provider)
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
		return classifyGeminiResponse(requestCtx, response), nil
	}
	if mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type")); err != nil || mediaType != "text/event-stream" {
		return modelFailure(commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR, false), nil
	}
	return readGeminiStream(requestCtx, response, chat.GetModel(), timer, send)
}

func geminiThinking(modelID, level string) (*geminiThinkingConfig, bool) {
	var index int
	switch level {
	case "":
		return nil, true
	case "minimal":
		index = 0
	case "low":
		index = 1
	case "medium":
		index = 2
	case "high":
		index = 3
	default:
		return nil, false
	}
	config := &geminiThinkingConfig{IncludeThoughts: true}
	// Gemini 3 起推荐使用离散档位。2.5 系列按 pi-ai 的各模型预算表映射。
	switch {
	case strings.HasPrefix(modelID, "gemini-2.5-pro"):
		config.Budget = [4]int{128, 2048, 8192, 32768}[index]
	case strings.HasPrefix(modelID, "gemini-2.5-flash-lite"):
		config.Budget = [4]int{512, 2048, 8192, 24576}[index]
	case strings.HasPrefix(modelID, "gemini-2.5-flash"):
		config.Budget = [4]int{128, 2048, 8192, 24576}[index]
	default:
		config.Level = strings.ToUpper(level)
	}
	return config, true
}

func geminiHistory(chat *modelsv1.ChatRequest) ([]geminiContent, bool) {
	history := make([]geminiContent, 0, len(chat.GetItems()))
	var role string
	var plainParts, replayParts []geminiPart
	var pairedAnswer bool
	flush := func() {
		parts := plainParts
		if role == "model" && pairedAnswer {
			parts = replayParts
		}
		if len(parts) > 0 {
			if last := len(history) - 1; last >= 0 && history[last].Role == role {
				history[last].Parts = append(history[last].Parts, parts...)
			} else {
				history = append(history, geminiContent{Role: role, Parts: parts})
			}
		}
		plainParts, replayParts, pairedAnswer = nil, nil, false
	}
	for _, item := range chat.GetItems() {
		var nextRole string
		var parts []geminiPart
		switch {
		case item.GetThinking() != nil:
			nextRole = "model"
		case item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT:
			nextRole = "model"
		case item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_USER:
			nextRole = "user"
		case item.GetMessage() != nil:
			return nil, false
		default:
			continue
		}
		if role != nextRole {
			flush()
			role = nextRole
		}
		for _, content := range item.GetMessage().GetContent() {
			if content.GetText() == nil {
				return nil, false
			}
			if value := content.GetText().GetText(); value != "" {
				parts = append(parts, geminiPart{Text: &value})
			}
		}
		plainParts = append(plainParts, parts...)
		if role == "user" {
			continue
		}
		// 完整回答和用户主动停止时保留的可见回答可以配对，异常中断只带回已有的可见文本。
		canReplay := item.GetStatus() == commonv1.ItemStatus_ITEM_STATUS_COMPLETED ||
			item.GetIncompleteReason() == commonv1.IncompleteReason_INCOMPLETE_REASON_USER_STOPPED
		if !canReplay || !proto.Equal(item.GetModel(), chat.GetModel()) {
			replayParts = append(replayParts, parts...)
			continue
		}
		pairedAnswer = pairedAnswer || len(parts) > 0
		// 来源已由 models 按服务、模型和服务修订号校验。这里恢复 Gemini Part 的边界。
		if privateParts := geminiReplayParts(item.GetProviderData().GetData()); len(privateParts) > 0 {
			replayParts = append(replayParts, privateParts...)
			continue
		}
		if value := item.GetThinking().GetText(); value != "" {
			parts = []geminiPart{{Text: &value, Thought: true}}
		}
		replayParts = append(replayParts, parts...)
	}
	flush()
	return history, true
}

func geminiReplayParts(data []byte) []geminiPart {
	if len(data) == 0 {
		return nil
	}
	var parts []geminiPart
	// 完成条目保存 Part 数组。停止快照保存按接收顺序附加的 Part 增量。
	if data[0] == '[' {
		if err := json.Unmarshal(data, &parts); err != nil {
			return nil
		}
		return parts
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	for {
		var part geminiPart
		if err := decoder.Decode(&part); err != nil {
			if err == io.EOF {
				return parts
			}
			return nil
		}
		parts = append(parts, part)
	}
}
