package models

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type service struct {
	db      *sqlite.DB
	secrets secretsv1.SecretServiceClient
	host    sdk.Host
	// 一次读取得到同一版服务配置与密钥，锁在发出网络请求前释放。
	credentialsMu sync.RWMutex
	circuit       circuits
}

func (s *service) prepareChat(ctx context.Context, request *modelsv1.ChatRequest) (*modelsv1.ProviderChatRequest, int64, error) {
	s.credentialsMu.RLock()
	model, err := readModel(ctx, s.db.Read, request.GetModel())
	if err == nil && !model.GetIsEnabled() {
		err = errModelNotFound
	}
	var provider *modelsv1.ProviderCredentials
	if err == nil {
		provider, err = s.readCredentials(ctx, model.GetRef().GetProviderId())
	}
	var revision int64
	if err == nil {
		revision, err = readProviderRevision(ctx, s.db.Read, model.GetRef().GetProviderId())
	}
	s.credentialsMu.RUnlock()
	if err != nil {
		return nil, 0, err
	}

	applyChatCompatibility(model, provider.GetConfig())
	capabilities := model.GetCapabilities()
	outputLimit := request.GetMaxOutputTokens()
	if (request.GetThinkingLevel() != "" && !slices.Contains(capabilities.GetThinkingLevels(), request.GetThinkingLevel())) ||
		outputLimit < 0 || outputLimit > capabilities.GetMaxOutputTokens() {
		return nil, 0, errInvalidChat
	}
	if outputLimit == 0 {
		outputLimit = capabilities.GetMaxOutputTokens()
	}
	items := filterItems(request, revision)
	for _, item := range items {
		if !capabilities.GetSupportsTools() && (item.GetToolCall() != nil || item.GetToolResult() != nil) {
			return nil, 0, errInvalidChat
		}
		parts := item.GetMessage().GetContent()
		if result := item.GetToolResult(); result != nil {
			parts = result.GetContent()
		}
		for _, part := range parts {
			if !capabilities.GetSupportsImageInput() && part.GetImage() != nil {
				return nil, 0, errInvalidChat
			}
		}
	}
	return &modelsv1.ProviderChatRequest{
		Provider: provider, Model: model,
		Chat: &modelsv1.ChatRequest{
			Model: model.GetRef(), Items: items, SystemPrompt: request.GetSystemPrompt(),
			ThinkingLevel: request.GetThinkingLevel(), MaxOutputTokens: outputLimit, Purpose: request.GetPurpose(),
		},
	}, revision, nil
}

func (s *service) openChat(ctx context.Context, input *modelsv1.ProviderChatRequest) (modelsv1.Provider_ChatClient, error) {
	adapter, err := s.resolveProvider(ctx, input.GetProvider().GetConfig().GetProtocol())
	if err != nil {
		return nil, err
	}
	upstream, err := adapter.Chat(ctx, input)
	if status.Code(err) == codes.Unavailable {
		err = errProviderUnavailable
	}
	return upstream, err
}

func (s *service) resolveModelForChat(ctx context.Context, model *modelsv1.Model) (*modelsv1.ProviderConfig, error) {
	config, err := s.readProviderConfig(ctx, model.GetRef().GetProviderId())
	if err != nil {
		return nil, err
	}
	applyChatCompatibility(model, config)
	return config, nil
}

func (s *service) readProviderConfig(ctx context.Context, id string) (*modelsv1.ProviderConfig, error) {
	config, err := readProvider(ctx, s.db.Read, id)
	if err != nil {
		return nil, err
	}
	config.Compatibility = resolveCompatibility(presets[config.GetPreset()].GetProvider().GetCompatibility(), config.GetCompatibility())
	return config, nil
}

func (s *service) readCredentials(ctx context.Context, id string) (*modelsv1.ProviderCredentials, error) {
	config, err := s.readProviderConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	key, err := s.readKey(ctx, id)
	if err != nil {
		return nil, err
	}
	return &modelsv1.ProviderCredentials{Config: config, ApiKey: key}, nil
}

func (s *service) resolveProvider(ctx context.Context, protocol modelsv1.ModelProtocol) (modelsv1.ProviderClient, error) {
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

func (s *service) listRemoteModels(ctx context.Context, id string) (*modelsv1.ListModelsResponse, *commonv1.RunError, error) {
	s.credentialsMu.RLock()
	provider, err := s.readCredentials(ctx, id)
	s.credentialsMu.RUnlock()
	if err != nil {
		return nil, nil, err
	}
	client, err := s.resolveProvider(ctx, provider.GetConfig().GetProtocol())
	if err != nil {
		return nil, nil, err
	}
	result, err := client.ListRemoteModels(ctx, &modelsv1.ListRemoteModelsRequest{Provider: provider})
	if err != nil || result.GetError() != nil {
		return nil, result.GetError(), err
	}
	response := &modelsv1.ListModelsResponse{}
	for _, remote := range result.GetModels() {
		response.Items = append(response.Items, catalogModel(provider.GetConfig(), remote.GetRef().GetModelId()))
	}
	return response, nil, nil
}

func (s *service) testConnection(ctx context.Context, id string) (*modelsv1.TestConnectionResponse, error) {
	s.credentialsMu.RLock()
	provider, err := s.readCredentials(ctx, id)
	var revision int64
	if err == nil {
		revision, err = readProviderRevision(ctx, s.db.Read, id)
	}
	s.credentialsMu.RUnlock()
	if err != nil {
		return nil, err
	}
	client, err := s.resolveProvider(ctx, provider.GetConfig().GetProtocol())
	if err != nil {
		return nil, err
	}
	result, err := client.TestConnection(ctx, &modelsv1.TestConnectionRequest{Provider: provider})
	if err != nil {
		return nil, err
	}
	result.Revision = revision
	return result, nil
}

func secretName(id string) string { return secretPrefix + id + "/api-key" }

func (s *service) readKey(ctx context.Context, id string) (string, error) {
	key, err := s.secrets.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: secretName(id)})
	if status.Code(err) == codes.NotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取模型服务的 API Key: %w", err)
	}
	return string(key.GetValue()), nil
}
