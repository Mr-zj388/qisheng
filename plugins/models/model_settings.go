package models

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

func (s *service) createModels(ctx context.Context, id string, request *modelsv1.CreateModelsRequest) (*modelsv1.ListModelsResponse, error) {
	ids := make([]string, 0, len(request.GetModelIds()))
	seen := make(map[string]bool)
	for _, id := range request.GetModelIds() {
		id = strings.TrimSpace(id)
		if !validModelID(id) {
			return nil, errInvalidModelID
		}
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	if len(ids) == 0 {
		return nil, errInvalidModelID
	}
	result := &modelsv1.ListModelsResponse{}
	err := s.writeModels(ctx, func(tx *sql.Tx) error {
		config, err := readProvider(ctx, tx, id)
		if err != nil {
			return err
		}
		for _, modelID := range ids {
			model := catalogModel(config, modelID)
			if err := storeModel(ctx, tx, model, true); err != nil {
				return err
			}
			saved, err := readModel(ctx, tx, model.GetRef())
			if err != nil {
				return err
			}
			result.Items = append(result.Items, saved)
		}
		return ensureDefaultModel(ctx, tx)
	})
	return result, err
}

func (s *service) updateModel(ctx context.Context, ref *commonv1.ModelRef, request *modelsv1.UpdateModelRequest) error {
	name := strings.TrimSpace(request.GetName())
	if name == "" || request.GetSortOrder() < 0 {
		return errInvalidModel
	}
	if err := validateCompatibility(request.GetCompatibility()); err != nil {
		return err
	}
	return s.writeModels(ctx, func(tx *sql.Tx) error {
		model, err := readModel(ctx, tx, ref)
		if err != nil {
			return err
		}
		model.Name = name
		model.CapabilityOverrides = request.GetCapabilityOverrides()
		if err := validateCapabilities(resolveCapabilities(model)); err != nil {
			return err
		}
		model.Compatibility, model.IsEnabled, model.SortOrder = request.GetCompatibility(), request.GetIsEnabled(), request.GetSortOrder()
		model.NeedsCapabilityConfirmation = model.GetNeedsCapabilityConfirmation() && !request.GetConfirmCapabilities()
		if err := storeModel(ctx, tx, model, false); err != nil {
			return err
		}
		if !model.GetIsEnabled() {
			return removeDefault(ctx, tx, ref)
		}
		return ensureDefaultModel(ctx, tx)
	})
}

func (s *service) deleteModel(ctx context.Context, ref *commonv1.ModelRef) error {
	return s.writeModels(ctx, func(tx *sql.Tx) error {
		if _, err := readModel(ctx, tx, ref); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE default_provider_id = ? AND default_model_id = ?",
			ref.GetProviderId(), ref.GetModelId()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM models WHERE provider_id = ? AND model_id = ?", ref.GetProviderId(), ref.GetModelId()); err != nil {
			return err
		}
		return ensureDefaultModel(ctx, tx)
	})
}

func (s *service) setDefaultModel(ctx context.Context, ref *commonv1.ModelRef) error {
	return s.writeModels(ctx, func(tx *sql.Tx) error {
		model, err := readModel(ctx, tx, ref)
		if err != nil {
			return err
		}
		if !model.GetIsEnabled() {
			return errModelNotFound
		}
		return writeDefaultModel(ctx, tx, ref)
	})
}

func removeDefault(ctx context.Context, tx *sql.Tx, ref *commonv1.ModelRef) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM settings WHERE default_provider_id = ? AND default_model_id = ?",
		ref.GetProviderId(), ref.GetModelId()); err != nil {
		return err
	}
	return ensureDefaultModel(ctx, tx)
}

func (s *service) writeModels(ctx context.Context, change func(*sql.Tx) error) error {
	tx, err := s.db.Write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始写入模型: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := change(tx); err != nil {
		return fmt.Errorf("写入模型: %w", err)
	}
	return tx.Commit()
}
