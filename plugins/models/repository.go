package models

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

func insertProvider(ctx context.Context, tx *sql.Tx, provider *modelsv1.ProviderConfig, model *modelsv1.Model) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO providers (id, name, protocol, base_url) VALUES (?, ?, ?, ?)",
		provider.GetId(), provider.GetName(), provider.GetProtocol(), provider.GetBaseUrl()); err != nil {
		return fmt.Errorf("写入模型服务: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO models (provider_id, model_id, name) VALUES (?, ?, ?)",
		provider.GetId(), model.GetRef().GetModelId(), model.GetName()); err != nil {
		return fmt.Errorf("写入模型登记: %w", err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO settings (id, default_provider_id, default_model_id) VALUES (1, ?, ?) ON CONFLICT(id) DO NOTHING",
		provider.GetId(), model.GetRef().GetModelId()); err != nil {
		return fmt.Errorf("设置初始默认模型: %w", err)
	}
	return nil
}

func readDefaultModel(ctx context.Context, db *sqlite.DB) (*modelsv1.Model, error) {
	var providerID, modelID, name string
	err := db.Read.QueryRowContext(ctx, `
		SELECT m.provider_id, m.model_id, m.name FROM settings s
		JOIN models m ON m.provider_id = s.default_provider_id AND m.model_id = s.default_model_id
		WHERE s.id = 1`).Scan(&providerID, &modelID, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errModelRequired
	}
	if err != nil {
		return nil, fmt.Errorf("读取默认模型: %w", err)
	}
	return registeredModel(providerID, modelID, name), nil
}

func readProviderModel(ctx context.Context, db *sqlite.DB, ref *commonv1.ModelRef) (*modelsv1.ProviderConfig, *modelsv1.Model, error) {
	provider := &modelsv1.ProviderConfig{Id: ref.GetProviderId()}
	var name string
	err := db.Read.QueryRowContext(ctx, `
		SELECT p.name, p.protocol, p.base_url, m.name FROM models m
		JOIN providers p ON p.id = m.provider_id
		WHERE m.provider_id = ? AND m.model_id = ?`, ref.GetProviderId(), ref.GetModelId()).Scan(
		&provider.Name, &provider.Protocol, &provider.BaseUrl, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, errModelNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("读取模型与所属服务: %w", err)
	}
	return provider, registeredModel(ref.GetProviderId(), ref.GetModelId(), name), nil
}
