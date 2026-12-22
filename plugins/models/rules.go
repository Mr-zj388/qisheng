package models

import (
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"golang.org/x/net/http/httpguts"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func normalizeProvider(config *modelsv1.ProviderConfig) error {
	config.Name = strings.TrimSpace(config.GetName())
	base, err := url.Parse(strings.TrimSpace(config.GetBaseUrl()))
	if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || strings.Contains(config.GetBaseUrl(), "#") {
		return errInvalidAddress
	}
	if port := base.Port(); port != "" {
		if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
			return errInvalidAddress
		}
	}
	switch config.GetProtocol() {
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES,
		modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES, modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI:
	default:
		return errInvalidProvider
	}
	if config.GetName() == "" {
		return errInvalidProvider
	}
	policy := config.GetRetryPolicy()
	if before, after := policy.GetMaxAttemptsBeforeOutput(), policy.GetMaxAttemptsAfterOutput(); before < 0 || before > 4 || after < 0 || after > 5 {
		return errInvalidRetryPolicy
	}
	config.BaseUrl = strings.TrimRight(base.String(), "/")
	headers := make(map[string]string, len(config.GetHeaders()))
	for name, value := range config.GetHeaders() {
		if !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value) {
			return errInvalidHeaders
		}
		name = textproto.CanonicalMIMEHeaderKey(name)
		switch name {
		case "Authorization", "Proxy-Authorization", "Cookie", "Cookie2", "Set-Cookie",
			"Api-Key", "X-Api-Key", "X-Goog-Api-Key", "X-Auth-Token", "X-Access-Token", "X-Session-Token",
			"X-Amz-Security-Token", "Ocp-Apim-Subscription-Key", "Cf-Access-Client-Id", "Cf-Access-Client-Secret",
			"X-Openrouter-Api-Key", "X-Litellm-Api-Key", "X-Helicone-Auth", "Helicone-Auth",
			"X-Portkey-Api-Key", "X-Portkey-Virtual-Key", "X-Forwarded-Authorization", "X-Authorization",
			"Host", "Connection", "Content-Length", "Transfer-Encoding", "Accept", "Content-Type":
			return errInvalidHeaders
		}
		if _, exists := headers[name]; exists {
			return errInvalidHeaders
		}
		headers[name] = strings.TrimSpace(value)
	}
	config.Headers = headers
	return validateCompatibility(config.GetCompatibility())
}

func normalizeKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if strings.ContainsFunc(key, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return "", errInvalidKey
	}
	return key, nil
}

func validModelID(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsFunc(id, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r)
	})
}

func conservativeCapabilities() *modelsv1.ModelCapabilities {
	return &modelsv1.ModelCapabilities{ContextWindowTokens: 32768, MaxOutputTokens: 4096}
}

func resolveCapabilities(model *modelsv1.Model) *modelsv1.ModelCapabilities {
	base := proto.CloneOf(model.GetBaseCapabilities())
	if overrides := model.GetCapabilityOverrides(); overrides != nil {
		if overrides.ContextWindowTokens != nil {
			base.ContextWindowTokens = overrides.GetContextWindowTokens()
		}
		if overrides.MaxOutputTokens != nil {
			base.MaxOutputTokens = overrides.GetMaxOutputTokens()
		}
		if overrides.SupportsImageInput != nil {
			base.SupportsImageInput = overrides.GetSupportsImageInput()
		}
		if overrides.SupportsTools != nil {
			base.SupportsTools = overrides.GetSupportsTools()
		}
		if thinking := overrides.GetThinking(); thinking != nil {
			base.ThinkingLevels = thinking.GetLevels()
		}
	}
	return base
}

func validateCapabilities(capabilities *modelsv1.ModelCapabilities) error {
	if output, window := capabilities.GetMaxOutputTokens(), capabilities.GetContextWindowTokens(); output <= 0 || window <= 0 || output > window {
		return errInvalidCapabilities
	}
	seen := make(map[string]bool)
	for _, level := range capabilities.GetThinkingLevels() {
		if !validModelID(level) || seen[level] {
			return errInvalidCapabilities
		}
		seen[level] = true
	}
	return nil
}

func catalogModel(config *modelsv1.ProviderConfig, modelID string) *modelsv1.Model {
	model := &modelsv1.Model{
		Ref:  &commonv1.ModelRef{ProviderId: config.GetId(), ModelId: modelID},
		Name: modelID, IsEnabled: true, BaseCapabilities: conservativeCapabilities(), NeedsCapabilityConfirmation: true,
	}
	for _, entry := range presets[config.GetPreset()].GetModels() {
		if entry.GetRef().GetModelId() == modelID {
			model.Name = entry.GetName()
			model.BaseCapabilities = proto.CloneOf(entry.GetCapabilities())
			model.NeedsCapabilityConfirmation = false
			break
		}
	}
	model.Capabilities = resolveCapabilities(model)
	return model
}

// 兼容值按 pi-ai 的字段类型保存，协议适配器收到逐字段合并后的配置。
func validateCompatibility(compatibility *structpb.Struct) error {
	for key, value := range compatibility.GetFields() {
		switch key {
		case "supportsDeveloperRole", "supportsReasoningEffort", "supportsUsageInStreaming",
			"supportsFinishReason", "requiresReasoningContentOnAssistantMessages", "requiresThinkingAsText", "supportsMaxOutputTokens",
			"forceAdaptiveThinking", "allowEmptySignature", "supportsToolResultImages", "supportsStrictMode":
			if _, ok := value.GetKind().(*structpb.Value_BoolValue); !ok {
				return errInvalidCompatibility
			}
		case "maxTokensField":
			if v := value.GetStringValue(); v != "max_tokens" && v != "max_completion_tokens" {
				return errInvalidCompatibility
			}
		case "thinkingFormat":
			switch value.GetStringValue() {
			case "openai", "openrouter", "deepseek", "ant-ling", "together", "baseten", "zai", "qwen",
				"chat-template", "qwen-chat-template", "string-thinking":
			default:
				return errInvalidCompatibility
			}
		case "chatTemplateKwargs", "chatTemplateArgs":
			if value.GetStructValue() == nil {
				return errInvalidCompatibility
			}
			for _, argument := range value.GetStructValue().GetFields() {
				switch argument.GetKind().(type) {
				case *structpb.Value_NullValue, *structpb.Value_BoolValue, *structpb.Value_NumberValue, *structpb.Value_StringValue:
				case *structpb.Value_StructValue:
					for name, value := range argument.GetStructValue().GetFields() {
						switch name {
						case "$var":
							switch value.GetStringValue() {
							case "thinking.enabled", "thinking.effort":
							case "thinking.budget":
								return errThinkingBudgetVariable
							default:
								return errInvalidCompatibility
							}
						case "omitWhenOff":
							if _, ok := value.GetKind().(*structpb.Value_BoolValue); !ok {
								return errInvalidCompatibility
							}
						default:
							return errInvalidCompatibility
						}
					}
					if argument.GetStructValue().GetFields()["$var"] == nil {
						return errInvalidCompatibility
					}
				default:
					return errInvalidCompatibility
				}
			}
		default:
			return errInvalidCompatibility
		}
	}
	return nil
}

func resolveCompatibility(layers ...*structpb.Struct) *structpb.Struct {
	fields := make(map[string]*structpb.Value)
	for _, layer := range layers {
		for key, value := range layer.GetFields() {
			fields[key] = value
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return &structpb.Struct{Fields: fields}
}

func applyChatCompatibility(model *modelsv1.Model, config *modelsv1.ProviderConfig) {
	model.Compatibility = resolveCompatibility(config.GetCompatibility(), model.GetCompatibility())
	if config.GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS {
		return
	}
	levels := model.GetCapabilities().GetThinkingLevels()
	if len(levels) == 0 || slices.Contains(levels, "none") || slices.Contains(levels, "off") {
		return
	}
	// 只有明确提供关闭参数的格式才能增加此档位。关闭全部思考能力的覆盖仍优先。
	switch model.GetCompatibility().GetFields()["thinkingFormat"].GetStringValue() {
	case "deepseek", "ant-ling", "zai", "qwen", "qwen-chat-template", "together", "string-thinking":
		model.Capabilities.ThinkingLevels = append(levels, "none")
	}
}
