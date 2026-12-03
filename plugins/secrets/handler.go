package secrets

import (
	"context"
	"strings"
	"unicode/utf8"

	secretsv1 "github.com/Mr-zj388/qisheng/gen/go/secrets/v1"
)

type handler struct {
	secretsv1.UnimplementedSecretServiceServer
	service service
}

func (h *handler) CreateSecret(ctx context.Context, req *secretsv1.CreateSecretRequest) (*secretsv1.CreateSecretResponse, error) {
	if err := validateSecretInput(req.GetName(), req.GetValue()); err != nil {
		return nil, err
	}
	if err := h.service.writeSecret(ctx, req.GetName(), req.GetValue(), true); err != nil {
		return nil, err
	}
	return &secretsv1.CreateSecretResponse{}, nil
}

func (h *handler) GetSecret(ctx context.Context, req *secretsv1.GetSecretRequest) (*secretsv1.GetSecretResponse, error) {
	if err := validateSecretName(req.GetName()); err != nil {
		return nil, err
	}
	value, err := h.service.getSecret(ctx, req.GetName())
	if err != nil {
		return nil, err
	}
	return &secretsv1.GetSecretResponse{Value: value}, nil
}

func (h *handler) UpdateSecret(ctx context.Context, req *secretsv1.UpdateSecretRequest) (*secretsv1.UpdateSecretResponse, error) {
	if err := validateSecretInput(req.GetName(), req.GetValue()); err != nil {
		return nil, err
	}
	if err := h.service.writeSecret(ctx, req.GetName(), req.GetValue(), false); err != nil {
		return nil, err
	}
	return &secretsv1.UpdateSecretResponse{}, nil
}

func (h *handler) DeleteSecret(ctx context.Context, req *secretsv1.DeleteSecretRequest) (*secretsv1.DeleteSecretResponse, error) {
	if err := validateSecretName(req.GetName()); err != nil {
		return nil, err
	}
	if err := h.service.deleteSecret(ctx, req.GetName()); err != nil {
		return nil, err
	}
	return &secretsv1.DeleteSecretResponse{}, nil
}

func (h *handler) ListSecrets(ctx context.Context, _ *secretsv1.ListSecretsRequest) (*secretsv1.ListSecretsResponse, error) {
	names, err := h.service.listSecrets(ctx)
	if err != nil {
		return nil, err
	}
	return &secretsv1.ListSecretsResponse{Names: names}, nil
}

func validateSecretName(name string) error {
	if name == "" || !utf8.ValidString(name) || strings.IndexByte(name, 0) >= 0 {
		return errInvalidName
	}
	return nil
}

func validateSecretInput(name string, value []byte) error {
	if err := validateSecretName(name); err != nil {
		return err
	}
	if len(value) == 0 {
		return errEmptyValue
	}
	return nil
}
