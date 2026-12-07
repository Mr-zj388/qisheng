package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	"github.com/google/uuid"
)

const settingsWriteTimeout = 10 * time.Second

func (s *service) createProvider(ctx context.Context, request *modelsv1.CreateProviderRequest) (*modelsv1.CreateProviderResponse, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成模型服务 ID: %w", err)
	}
	config := &modelsv1.ProviderConfig{
		Id: id.String(), Name: request.GetName(), Protocol: request.GetProtocol(), BaseUrl: request.GetBaseUrl(),
		Preset: request.GetPreset(), Headers: request.GetHeaders(), Compatibility: request.GetCompatibility(),
		RetryPolicy: request.GetRetryPolicy(),
	}
	preset := presets[config.GetPreset()]
	if config.GetPreset() != "" && preset == nil {
		return nil, errUnknownPreset
	}
	defaults := preset.GetProvider()
	if config.GetName() == "" {
		config.Name = defaults.GetName()
	}
	if config.GetProtocol() == modelsv1.ModelProtocol_MODEL_PROTOCOL_UNSPECIFIED {
		config.Protocol = defaults.GetProtocol()
	}
	if config.GetBaseUrl() == "" {
		config.BaseUrl = defaults.GetBaseUrl()
	}
	if err := normalizeProvider(config); err != nil {
		return nil, err
	}
	key, err := normalizeKey(request.GetApiKey())
	if err != nil {
		return nil, err
	}
	response := &modelsv1.CreateProviderResponse{Provider: config, HasApiKey: key != ""}
	if modelID := strings.TrimSpace(request.GetModelId()); modelID != "" {
		if !validModelID(modelID) {
			return nil, errInvalidModelID
		}
		response.Models = append(response.Models, catalogModel(config, modelID))
	} else {
		for index, entry := range preset.GetModels() {
			model := catalogModel(config, entry.GetRef().GetModelId())
			model.SortOrder = int32(index)
			response.Models = append(response.Models, model)
		}
	}
	if len(response.Models) != 0 {
		response.Model = response.Models[0]
	}
	err = s.writeProvider(ctx, config.GetId(), func(ctx context.Context, tx *sql.Tx) (*string, error) {
		if err := storeProvider(ctx, tx, config, true); err != nil {
			return nil, err
		}
		for _, model := range response.Models {
			if err := storeModel(ctx, tx, model, true); err != nil {
				return nil, err
			}
		}
		return &key, ensureDefaultModel(ctx, tx)
	})
	return response, err
}

func (s *service) updateProvider(ctx context.Context, id string, request *modelsv1.UpdateProviderRequest) error {
	config := &modelsv1.ProviderConfig{
		Id: id, Name: request.GetName(), BaseUrl: request.GetBaseUrl(), Protocol: request.GetProtocol(),
		Headers: request.GetHeaders(), Compatibility: request.GetCompatibility(),
		RetryPolicy: request.GetRetryPolicy(),
	}
	if err := normalizeProvider(config); err != nil {
		return err
	}
	var key *string
	if request.ApiKey != nil {
		normalized, err := normalizeKey(request.GetApiKey())
		if err != nil {
			return err
		}
		key = &normalized
	}
	return s.writeProvider(ctx, id, func(ctx context.Context, tx *sql.Tx) (*string, error) {
		old, err := readProvider(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		config.Preset = old.GetPreset()
		if config.RetryPolicy == nil {
			config.RetryPolicy = old.GetRetryPolicy()
		}
		return key, storeProvider(ctx, tx, config, false)
	})
}

func (s *service) deleteProvider(ctx context.Context, id string) error {
	return s.writeProvider(ctx, id, func(ctx context.Context, tx *sql.Tx) (*string, error) {
		if _, err := readProvider(ctx, tx, id); err != nil {
			return nil, err
		}
		for _, query := range []string{
			"DELETE FROM settings WHERE default_provider_id = ?",
			"DELETE FROM models WHERE provider_id = ?",
			"DELETE FROM providers WHERE id = ?",
		} {
			if _, err := tx.ExecContext(ctx, query, id); err != nil {
				return nil, err
			}
		}
		return new(""), ensureDefaultModel(ctx, tx)
	})
}

// 写入开始后完成提交或密钥补偿，HTTP 客户端断开不打断收尾。
func (s *service) writeProvider(ctx context.Context, id string, change func(context.Context, *sql.Tx) (*string, error)) error {
	s.credentialsMu.Lock()
	defer s.credentialsMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	retainedCtx, releaseRequester := retainRequester(s.host, ctx, 2*settingsWriteTimeout)
	defer releaseRequester()
	writeCtx, cancel := context.WithTimeout(retainedCtx, settingsWriteTimeout)
	defer cancel()
	tx, err := s.db.Write.BeginTx(writeCtx, nil)
	if err != nil {
		return fmt.Errorf("开始写入模型服务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	key, err := change(writeCtx, tx)
	if err != nil {
		return fmt.Errorf("写入模型服务: %w", err)
	}
	var previous string
	if key != nil {
		previous, err = s.readKey(writeCtx, id)
		if err != nil {
			return err
		}
		if err := s.changeKey(writeCtx, id, previous, *key); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		if key != nil && previous != *key {
			cleanup, cancel := context.WithTimeout(retainedCtx, settingsWriteTimeout)
			defer cancel()
			err = errors.Join(err, s.changeKey(cleanup, id, *key, previous))
		}
		return fmt.Errorf("提交模型服务设置: %w", err)
	}
	return nil
}

func retainRequester(host sdk.Host, ctx context.Context, ttl time.Duration) (context.Context, func()) {
	if host != nil {
		return host.RetainRequester(ctx, ttl)
	}
	return context.WithoutCancel(ctx), func() {}
}

func (s *service) changeKey(ctx context.Context, id, previous, key string) error {
	var err error
	name := secretName(id)
	switch {
	case previous == key:
		return nil
	case key == "":
		_, err = s.secrets.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: name})
	case previous == "":
		_, err = s.secrets.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: name, Value: []byte(key)})
	default:
		_, err = s.secrets.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: name, Value: []byte(key)})
	}
	if err != nil {
		return fmt.Errorf("写入模型服务的 API Key: %w", err)
	}
	return nil
}

func (s *service) providerSettings(ctx context.Context, id string, cursor string, limit int) (*modelsv1.ListProvidersResponse, error) {
	s.credentialsMu.RLock()
	defer s.credentialsMu.RUnlock()
	tx, err := s.db.Read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var providers []*modelsv1.ProviderConfig
	if id != "" {
		provider, err := readProvider(ctx, tx, id)
		if err != nil {
			return nil, err
		}
		providers = append(providers, provider)
	} else {
		providers, err = readProviders(ctx, tx, cursor, limit+1)
		if err != nil {
			return nil, err
		}
	}
	result := &modelsv1.ListProvidersResponse{}
	if id == "" && len(providers) > limit {
		providers = providers[:limit]
		result.NextCursor = providers[limit-1].GetId()
	}
	keys, err := s.secrets.ListSecrets(ctx, &secretsv1.ListSecretsRequest{})
	if err != nil {
		return nil, fmt.Errorf("读取已设置的模型服务密钥名: %w", err)
	}
	names := make(map[string]bool, len(keys.GetNames()))
	for _, name := range keys.GetNames() {
		names[name] = true
	}
	for _, provider := range providers {
		models, err := readModels(ctx, tx, provider.GetId())
		if err != nil {
			return nil, err
		}
		revision, err := readProviderRevision(ctx, tx, provider.GetId())
		if err != nil {
			return nil, err
		}
		result.Items = append(result.Items, &modelsv1.ProviderSettings{
			Provider: provider, Models: models, HasApiKey: names[secretName(provider.GetId())], Revision: revision,
			CircuitState: s.circuit.state(provider.GetId()),
		})
	}
	return result, nil
}
