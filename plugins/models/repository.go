package models

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const providerRetryColumns = "max_attempts_before_output, max_attempts_after_output"
const providerColumns = "id, name, protocol, base_url, preset, headers, compatibility, " + providerRetryColumns
const modelColumns = "provider_id, model_id, name, base_capabilities, capability_overrides, compatibility, is_enabled, sort_order, needs_confirmation"

type scanner interface{ Scan(...any) error }

type queries interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readEnabledModels(ctx context.Context, q queries) ([]*modelsv1.EnabledModel, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT m.provider_id, m.model_id, m.name, p.name
		FROM models m JOIN providers p ON p.id = m.provider_id
		WHERE m.is_enabled = 1
		ORDER BY p.name, p.id, m.sort_order, m.model_id`)
	if err != nil {
		return nil, fmt.Errorf("查询已启用模型: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var items []*modelsv1.EnabledModel
	for rows.Next() {
		model := &modelsv1.EnabledModel{Ref: &commonv1.ModelRef{}}
		if err := rows.Scan(&model.Ref.ProviderId, &model.Ref.ModelId, &model.Name, &model.ProviderName); err != nil {
			return nil, fmt.Errorf("读取已启用模型: %w", err)
		}
		items = append(items, model)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历已启用模型: %w", err)
	}
	return items, nil
}

func scanProvider(row scanner) (*modelsv1.ProviderConfig, error) {
	provider := &modelsv1.ProviderConfig{}
	var headers string
	var compatibility []byte
	var policy modelsv1.RetryPolicy
	if err := row.Scan(&provider.Id, &provider.Name, &provider.Protocol, &provider.BaseUrl,
		&provider.Preset, &headers, &compatibility, &policy.MaxAttemptsBeforeOutput, &policy.MaxAttemptsAfterOutput); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(headers), &provider.Headers); err != nil {
		return nil, fmt.Errorf("解析已保存的附加请求头: %w", err)
	}
	if len(compatibility) > 0 {
		provider.Compatibility = &structpb.Struct{}
		if err := proto.Unmarshal(compatibility, provider.Compatibility); err != nil {
			return nil, fmt.Errorf("解析已保存的服务兼容开关: %w", err)
		}
	}
	if policy.MaxAttemptsBeforeOutput != nil || policy.MaxAttemptsAfterOutput != nil {
		provider.RetryPolicy = &policy
	}
	return provider, nil
}

func readProviderRetryPolicy(ctx context.Context, q queries, id string) (*modelsv1.RetryPolicy, error) {
	var policy modelsv1.RetryPolicy
	err := q.QueryRowContext(ctx, "SELECT "+providerRetryColumns+" FROM providers WHERE id = ?", id).
		Scan(&policy.MaxAttemptsBeforeOutput, &policy.MaxAttemptsAfterOutput)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errModelNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("读取模型服务重试策略: %w", err)
	}
	if policy.MaxAttemptsBeforeOutput == nil && policy.MaxAttemptsAfterOutput == nil {
		return nil, nil
	}
	return &policy, nil
}

func readProvider(ctx context.Context, q queries, id string) (*modelsv1.ProviderConfig, error) {
	provider, err := scanProvider(q.QueryRowContext(ctx, "SELECT "+providerColumns+" FROM providers WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errProviderNotFound
	}
	return provider, err
}

func readProviders(ctx context.Context, q queries, cursor string, limit int) ([]*modelsv1.ProviderConfig, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+providerColumns+" FROM providers WHERE id > ? ORDER BY id LIMIT ?", cursor, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var providers []*modelsv1.ProviderConfig
	for rows.Next() {
		provider, err := scanProvider(rows)
		if err != nil {
			return nil, err
		}
		providers = append(providers, provider)
	}
	return providers, rows.Err()
}

func storeProvider(ctx context.Context, tx *sql.Tx, provider *modelsv1.ProviderConfig, create bool) error {
	headers, err := json.Marshal(provider.GetHeaders())
	if err != nil {
		return err
	}
	compatibility, err := proto.Marshal(provider.GetCompatibility())
	if err != nil {
		return err
	}
	policy := provider.GetRetryPolicy()
	if policy == nil {
		policy = &modelsv1.RetryPolicy{}
	}
	query := `UPDATE providers SET name = ?, protocol = ?, base_url = ?, preset = ?, headers = ?, compatibility = ?,
		max_attempts_before_output = ?, max_attempts_after_output = ?, revision = revision + 1 WHERE id = ?`
	if create {
		query = `INSERT INTO providers (name, protocol, base_url, preset, headers, compatibility,
			max_attempts_before_output, max_attempts_after_output, id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	}
	_, err = tx.ExecContext(ctx, query, provider.GetName(), provider.GetProtocol(), provider.GetBaseUrl(),
		provider.GetPreset(), string(headers), compatibility, policy.MaxAttemptsBeforeOutput, policy.MaxAttemptsAfterOutput, provider.GetId())
	return err
}

func readProviderRevision(ctx context.Context, q queries, id string) (int64, error) {
	var revision int64
	err := q.QueryRowContext(ctx, "SELECT revision FROM providers WHERE id = ?", id).Scan(&revision)
	return revision, err
}

func scanModel(row scanner) (*modelsv1.Model, error) {
	model := &modelsv1.Model{Ref: &commonv1.ModelRef{}, BaseCapabilities: conservativeCapabilities()}
	var base, overrides, compatibility []byte
	if err := row.Scan(&model.Ref.ProviderId, &model.Ref.ModelId, &model.Name, &base, &overrides,
		&compatibility, &model.IsEnabled, &model.SortOrder, &model.NeedsCapabilityConfirmation); err != nil {
		return nil, err
	}
	if len(base) > 0 {
		if err := proto.Unmarshal(base, model.BaseCapabilities); err != nil {
			return nil, fmt.Errorf("解析已保存的模型基础能力: %w", err)
		}
	}
	if len(overrides) > 0 {
		model.CapabilityOverrides = &modelsv1.CapabilityOverrides{}
		if err := proto.Unmarshal(overrides, model.CapabilityOverrides); err != nil {
			return nil, fmt.Errorf("解析已保存的模型能力覆盖: %w", err)
		}
	}
	if len(compatibility) > 0 {
		model.Compatibility = &structpb.Struct{}
		if err := proto.Unmarshal(compatibility, model.Compatibility); err != nil {
			return nil, fmt.Errorf("解析已保存的模型兼容开关: %w", err)
		}
	}
	model.Capabilities = resolveCapabilities(model)
	return model, nil
}

func readModel(ctx context.Context, q queries, ref *commonv1.ModelRef) (*modelsv1.Model, error) {
	model, err := scanModel(q.QueryRowContext(ctx, "SELECT "+modelColumns+" FROM models WHERE provider_id = ? AND model_id = ?",
		ref.GetProviderId(), ref.GetModelId()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errModelNotFound
	}
	return model, err
}

func readModels(ctx context.Context, q queries, id string) ([]*modelsv1.Model, error) {
	rows, err := q.QueryContext(ctx, "SELECT "+modelColumns+" FROM models WHERE provider_id = ? ORDER BY sort_order, model_id", id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var models []*modelsv1.Model
	for rows.Next() {
		model, err := scanModel(rows)
		if err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, rows.Err()
}

func storeModel(ctx context.Context, tx *sql.Tx, model *modelsv1.Model, create bool) error {
	base, err := proto.Marshal(model.GetBaseCapabilities())
	if err != nil {
		return err
	}
	overrides, err := proto.Marshal(model.GetCapabilityOverrides())
	if err != nil {
		return err
	}
	compatibility, err := proto.Marshal(model.GetCompatibility())
	if err != nil {
		return err
	}
	query := `UPDATE models SET name = ?, base_capabilities = ?, capability_overrides = ?, compatibility = ?,
		is_enabled = ?, sort_order = ?, needs_confirmation = ? WHERE provider_id = ? AND model_id = ?`
	if create {
		query = `INSERT INTO models (name, base_capabilities, capability_overrides, compatibility, is_enabled,
			sort_order, needs_confirmation, provider_id, model_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (provider_id, model_id) DO NOTHING`
	}
	_, err = tx.ExecContext(ctx, query, model.GetName(), base, overrides, compatibility, model.GetIsEnabled(),
		model.GetSortOrder(), model.GetNeedsCapabilityConfirmation(), model.GetRef().GetProviderId(), model.GetRef().GetModelId())
	return err
}

func readDefaultModel(ctx context.Context, q queries) (*modelsv1.Model, error) {
	model, err := scanModel(q.QueryRowContext(ctx, `SELECT `+modelColumns+` FROM models
		WHERE (provider_id, model_id) = (SELECT default_provider_id, default_model_id FROM settings WHERE id = 1)
		AND is_enabled = 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errModelRequired
	}
	return model, err
}

func writeDefaultModel(ctx context.Context, tx *sql.Tx, ref *commonv1.ModelRef) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO settings (id, default_provider_id, default_model_id) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET default_provider_id = excluded.default_provider_id, default_model_id = excluded.default_model_id`,
		ref.GetProviderId(), ref.GetModelId())
	return err
}

func ensureDefaultModel(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO settings (id, default_provider_id, default_model_id)
		SELECT 1, provider_id, model_id FROM models WHERE is_enabled = 1 ORDER BY provider_id, sort_order, model_id LIMIT 1
		ON CONFLICT(id) DO NOTHING`)
	return err
}
