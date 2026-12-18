package llmapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/proto"
)

var geminiModelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,255}$`)

var geminiVersion = regexp.MustCompile(`(?i)^gemini-([0-9]+)(?:[.-]|$)`)

type geminiFunctionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type geminiFunctionResponse struct {
	Parts    []geminiPart      `json:"parts,omitempty"`
	ID       string            `json:"id,omitempty"`
	Name     string            `json:"name"`
	Response map[string]string `json:"response"`
}

type geminiPart struct {
	InlineData *imageData              `json:"inlineData,omitempty"`
	Call       *geminiFunctionCall     `json:"functionCall,omitempty"`
	Result     *geminiFunctionResponse `json:"functionResponse,omitempty"`
	Text       *string                 `json:"text,omitempty"`
	Thought    bool                    `json:"thought,omitempty"`
	Signature  string                  `json:"thoughtSignature,omitempty"`
}

// 文本和思考的专有数据只保留这三个字段。图片必须经附件句柄读取，工具调用单独处理。
type geminiTextPart struct {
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

func (h *handler) chatGemini(ctx context.Context, request chatInput, send func(*commonv1.RunEvent) error) (*commonv1.RunFinished, error) {
	provider, chat := request.GetProvider(), request.GetChat()
	modelID := strings.TrimPrefix(chat.GetModel().GetModelId(), "models/")
	// 兼容服务允许厂商前缀。逐段沿用模型 ID 校验，版本和思考档位只看模型名。
	name := modelID
	if vendor, short, ok := strings.Cut(modelID, "/"); ok {
		if !geminiModelID.MatchString(vendor) {
			return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
		}
		name = short
	}
	if len(modelID) > 256 || !geminiModelID.MatchString(name) {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	thinking, ok := geminiThinking(name, chat.GetThinkingLevel())
	var major int
	if match := geminiVersion.FindStringSubmatch(name); match != nil {
		major, _ = strconv.Atoi(match[1])
	}
	history, validHistory := geminiHistory(request, request.supports("supportsToolResultImages", major >= 3))
	if !ok || !validHistory {
		return modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false), nil
	}
	var payload struct {
		Tools             []map[string]any `json:"tools,omitempty"`
		ToolConfig        map[string]any   `json:"toolConfig,omitempty"`
		Contents          []geminiContent  `json:"contents"`
		SystemInstruction *geminiContent   `json:"systemInstruction,omitempty"`
		GenerationConfig  struct {
			MaxOutputTokens int32                 `json:"maxOutputTokens,omitempty"`
			ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
		} `json:"generationConfig"`
	}
	payload.Contents = history
	if len(chat.GetTools()) > 0 {
		var declarations []map[string]any
		config := map[string]any{"mode": "AUTO"}
		for _, tool := range chat.GetTools() {
			if tool.GetStrict() && request.supports("supportsStrictMode", major >= 3) {
				config["mode"] = "VALIDATED"
			}
			declarations = append(declarations, map[string]any{"name": tool.GetName(), "description": tool.GetDescription(), "parametersJsonSchema": toolSchema(tool)})
		}
		payload.Tools = []map[string]any{{"functionDeclarations": declarations}}

		choice := chat.GetToolChoice()
		switch choice.GetMode() {
		case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NONE:
			config["mode"] = "NONE"
		case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_REQUIRED:
			config["mode"] = "ANY"
		case modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED:
			config["mode"] = "ANY"
			config["allowedFunctionNames"] = []string{choice.GetName()}
		}
		payload.ToolConfig = map[string]any{"functionCallingConfig": config}
	}
	if prompt := chat.GetSystemPrompt(); prompt != "" {
		payload.SystemInstruction = &geminiContent{Parts: []geminiPart{{Text: &prompt}}}
	}
	payload.GenerationConfig.MaxOutputTokens = chat.GetMaxOutputTokens()
	payload.GenerationConfig.ThinkingConfig = thinking
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if len(request.images) > 0 && len(body) > geminiInlineLimit {
		return inputFailure(errGeminiInline), nil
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

func geminiHistory(request chatInput, inline bool) ([]geminiContent, bool) {
	chat := request.GetChat()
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
			if last := len(history) - 1; last >= 0 && history[last].Role == role && history[last].Parts[0].Result == nil {
				history[last].Parts = append(history[last].Parts, parts...)
			} else {
				history = append(history, geminiContent{Role: role, Parts: parts})
			}
		}
		plainParts, replayParts, pairedAnswer = nil, nil, false
	}
	calls := make(map[string]*geminiFunctionCall)
	items := chat.GetItems()
	if !inline && len(request.images) > 0 {
		items = separateToolImages(items)
	}
	for _, item := range items {
		var nextRole string
		var parts []geminiPart
		switch {
		case item.GetToolCall() != nil:
			nextRole = "model"
			call := item.GetToolCall()
			replay := replayTool(item, chat.GetModel())
			fn := &geminiFunctionCall{ID: replay.ToolCallID, Name: call.GetName(), Args: objectArguments(call)}
			calls[call.GetCallId()] = fn
			parts = []geminiPart{{Call: fn, Signature: replay.Signature}}
		case item.GetToolResult() != nil:
			nextRole = "user"
			result := item.GetToolResult()
			fn := calls[result.GetCallId()]
			if fn == nil {
				return nil, false
			}
			key := "output"
			if result.GetIsError() {
				key = "error"
			}
			response := &geminiFunctionResponse{ID: fn.ID, Name: fn.Name}
			var text strings.Builder
			for _, part := range result.GetContent() {
				if ref := part.GetImage(); ref != nil {
					image := request.images[ref.GetAttachmentId()]
					response.Parts = append(response.Parts, geminiPart{InlineData: &image})
				} else {
					text.WriteString(part.GetText().GetText())
				}
			}
			response.Response = map[string]string{key: text.String()}
			parts = []geminiPart{{Result: response}}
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
		// 函数响应必须成批连续回传，旧协议的图片使用独立的后一条 user 消息。
		if role != nextRole || (len(plainParts) > 0 && plainParts[0].Result != nil && item.GetToolResult() == nil) {
			flush()
			role = nextRole
		}
		for _, content := range item.GetMessage().GetContent() {
			if ref := content.GetImage(); ref != nil {
				image := request.images[ref.GetAttachmentId()]
				parts = append(parts, geminiPart{InlineData: &image})
				continue
			}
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
		if item.GetToolCall() != nil {
			replayParts = append(replayParts, parts...)
			continue
		}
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
	var saved []geminiTextPart
	// 完成条目保存 Part 数组。停止快照保存按接收顺序附加的 Part 增量。
	if data[0] == '[' {
		if err := json.Unmarshal(data, &saved); err != nil {
			return nil
		}
	} else {
		decoder := json.NewDecoder(bytes.NewReader(data))
		for {
			var part geminiTextPart
			err := decoder.Decode(&part)
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil
			}
			saved = append(saved, part)
		}
	}
	parts := make([]geminiPart, 0, len(saved))
	for _, part := range saved {
		if part.Text != nil || part.Signature != "" {
			parts = append(parts, geminiPart{Text: part.Text, Thought: part.Thought, Signature: part.Signature})
		}
	}
	return parts
}
