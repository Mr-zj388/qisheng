package models

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/gen/go/secrets/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const registrationTimeout = 10 * time.Second

type service struct {
	db      *sqlite.DB
	secrets secretsv1.SecretServiceClient
	host    sdk.Host
}

func (s service) createProvider(ctx context.Context, request *modelsv1.CreateProviderRequest) (*modelsv1.CreateProviderResponse, error) {
	name, modelID, key := strings.TrimSpace(request.GetName()), strings.TrimSpace(request.GetModelId()), strings.TrimSpace(request.GetApiKey())
	base, err := url.Parse(strings.TrimSpace(request.GetBaseUrl()))
	if err != nil || base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || strings.Contains(request.GetBaseUrl(), "#") ||
		name == "" || modelID == "" || strings.IndexFunc(modelID, unicode.IsControl) >= 0 ||
		request.GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS {
		return nil, errInvalidProvider
	}
	if strings.IndexFunc(key, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return nil, errInvalidKey
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成模型服务 ID: %w", err)
	}
	config := &modelsv1.ProviderConfig{
		Id: id.String(), Name: name, Protocol: request.GetProtocol(), BaseUrl: strings.TrimRight(base.String(), "/"),
	}
	model := registeredModel(config.GetId(), modelID, modelID)

	// 登记开始后收尾，避免客户端取消使密钥和数据库落在不同的提交状态。
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), registrationTimeout)
	defer cancel()
	tx, err := s.db.Write.BeginTx(writeCtx, nil)
	if err != nil {
		return nil, fmt.Errorf("开始登记模型服务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := insertProvider(writeCtx, tx, config, model); err != nil {
		return nil, err
	}
	secret := secretName(config.GetId())
	if key != "" {
		if _, err := s.secrets.CreateSecret(writeCtx, &secretsv1.CreateSecretRequest{Name: secret, Value: []byte(key)}); err != nil {
			return nil, fmt.Errorf("保存模型服务的 API Key: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		if key != "" {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), registrationTimeout)
			defer cancel()
			_, cleanupErr := s.secrets.DeleteSecret(cleanup, &secretsv1.DeleteSecretRequest{Name: secret})
			err = errors.Join(err, cleanupErr)
		}
		return nil, fmt.Errorf("提交模型服务登记: %w", err)
	}
	return &modelsv1.CreateProviderResponse{Provider: config, Model: model, HasApiKey: key != ""}, nil
}

func (s service) chat(ctx context.Context, request *modelsv1.ChatRequest) (modelsv1.Provider_ChatClient, error) {
	config, model, err := readProviderModel(ctx, s.db, request.GetModel())
	if err != nil {
		return nil, err
	}
	capabilities := model.GetCapabilities()
	outputLimit := request.GetMaxOutputTokens()
	if (request.GetThinkingLevel() != "" && !slices.Contains(capabilities.GetThinkingLevels(), request.GetThinkingLevel())) ||
		outputLimit < 0 || outputLimit > capabilities.GetMaxOutputTokens() {
		return nil, errInvalidChat
	}
	if outputLimit == 0 {
		outputLimit = capabilities.GetMaxOutputTokens()
	}
	items := filterItems(request)
	for _, item := range items {
		if !capabilities.GetSupportsTools() && (item.GetToolCall() != nil || item.GetToolResult() != nil) {
			return nil, errInvalidChat
		}
		for _, part := range item.GetMessage().GetContent() {
			if !capabilities.GetSupportsImageInput() && part.GetImage() != nil {
				return nil, errInvalidChat
			}
		}
	}
	adapter, err := s.resolveProvider(ctx, config.GetProtocol())
	if err != nil {
		return nil, err
	}
	key, err := s.secrets.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: secretName(config.GetId())})
	if err != nil && status.Code(err) != codes.NotFound {
		return nil, fmt.Errorf("读取模型服务的 API Key: %w", err)
	}
	return adapter.Chat(ctx, &modelsv1.ProviderChatRequest{
		Provider: &modelsv1.ProviderCredentials{Config: config, ApiKey: string(key.GetValue())},
		Model:    model,
		Chat: &modelsv1.ChatRequest{
			Model: model.GetRef(), Items: items, SystemPrompt: request.GetSystemPrompt(),
			ThinkingLevel: request.GetThinkingLevel(), MaxOutputTokens: outputLimit, Purpose: request.GetPurpose(),
		},
	})
}

func (s service) resolveProvider(ctx context.Context, protocol modelsv1.ModelProtocol) (modelsv1.ProviderClient, error) {
	providers, err := s.host.Providers(modelsv1.Provider_ServiceDesc.ServiceName)
	if err != nil {
		return nil, fmt.Errorf("取得模型协议提供方: %w", err)
	}
	for _, provider := range providers {
		client := modelsv1.NewProviderClient(provider.Conn)
		description, err := client.Describe(ctx, &modelsv1.DescribeRequest{})
		if err != nil {
			s.host.Logger().WarnContext(ctx, "读取模型协议提供方能力失败", "provider_id", provider.PluginID, "status", status.Code(err))
			continue
		}
		if slices.Contains(description.GetProtocols(), protocol) {
			return client, nil
		}
	}
	return nil, errProviderUnavailable
}

func secretName(id string) string { return secretPrefix + id + "/api-key" }

func registeredModel(providerID, modelID, name string) *modelsv1.Model {
	return &modelsv1.Model{
		Ref:  &commonv1.ModelRef{ProviderId: providerID, ModelId: modelID},
		Name: name, IsEnabled: true,
		Capabilities: &modelsv1.ModelCapabilities{ContextWindowTokens: 32768, MaxOutputTokens: 4096},
	}
}
