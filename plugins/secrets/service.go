package secrets

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type service struct {
	plugins kernelv1.PluginServiceClient
	repo    repository
}

type secretKey struct {
	pluginID string
	name     string
}

func (k secretKey) entropy() []byte {
	// 插件 ID 不含 NUL，分隔符消除拼接歧义。
	return []byte(k.pluginID + "\x00" + k.name)
}

func (s service) callerPermissions(ctx context.Context) (string, *kernelv1.Permissions, error) {
	id := sdk.CallerID(ctx)
	if id == "" {
		return "", nil, errCallerRequired
	}
	response, err := s.plugins.GetPluginManifest(ctx, &kernelv1.GetPluginManifestRequest{PluginId: id})
	if status.Code(err) == codes.NotFound {
		return "", nil, errCallerRequired
	}
	if err != nil {
		return "", nil, fmt.Errorf("读取密钥调用方清单: %w", err)
	}
	return id, response.GetManifest().GetPermissions(), nil
}

func canAccessSecret(permissions *kernelv1.Permissions, name string) bool {
	return slices.Contains(permissions.GetSecretNames(), name) ||
		slices.ContainsFunc(permissions.GetSecretNamePrefixes(), func(prefix string) bool {
			return strings.HasPrefix(name, prefix)
		})
}

func (s service) authorizeSecret(ctx context.Context, name string) (secretKey, error) {
	id, permissions, err := s.callerPermissions(ctx)
	if err != nil {
		return secretKey{}, err
	}
	if !canAccessSecret(permissions, name) {
		return secretKey{}, errNameNotDeclared
	}
	return secretKey{pluginID: id, name: name}, nil
}

func (s service) createSecret(ctx context.Context, name string, value []byte) error {
	key, ciphertext, err := s.encryptSecretForCaller(ctx, name, value)
	if err != nil {
		return err
	}
	return s.repo.insertSecret(ctx, key, ciphertext)
}

func (s service) updateSecret(ctx context.Context, name string, value []byte) error {
	key, ciphertext, err := s.encryptSecretForCaller(ctx, name, value)
	if err != nil {
		return err
	}
	return s.repo.updateSecret(ctx, key, ciphertext)
}

func (s service) encryptSecretForCaller(ctx context.Context, name string, value []byte) (secretKey, []byte, error) {
	key, err := s.authorizeSecret(ctx, name)
	if err != nil {
		return secretKey{}, nil, err
	}
	ciphertext, err := protectSecret(value, key.entropy())
	if err != nil {
		return secretKey{}, nil, fmt.Errorf("加密密钥: %w", err)
	}
	return key, ciphertext, nil
}

func (s service) getSecret(ctx context.Context, name string) ([]byte, error) {
	key, err := s.authorizeSecret(ctx, name)
	if err != nil {
		return nil, err
	}
	ciphertext, err := s.repo.getSecretCiphertext(ctx, key)
	if err != nil {
		return nil, err
	}
	value, err := unprotectSecret(ciphertext, key.entropy())
	if err != nil {
		return nil, fmt.Errorf("解密密钥: %w", err)
	}
	return value, nil
}

func (s service) deleteSecret(ctx context.Context, name string) error {
	key, err := s.authorizeSecret(ctx, name)
	if err != nil {
		return err
	}
	return s.repo.deleteSecret(ctx, key)
}

func (s service) listSecrets(ctx context.Context) ([]string, error) {
	id, permissions, err := s.callerPermissions(ctx)
	if err != nil {
		return nil, err
	}
	if len(permissions.GetSecretNames()) == 0 && len(permissions.GetSecretNamePrefixes()) == 0 {
		return nil, nil
	}
	names, err := s.repo.findSecretNames(ctx, id)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(names, func(name string) bool { return !canAccessSecret(permissions, name) }), nil
}
