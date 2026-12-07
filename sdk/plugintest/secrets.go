package plugintest

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var (
	errSecretCallerRequired  = errs.New("SECRET_CALLER_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "密钥服务需要插件调用方身份")
	errSecretNameNotDeclared = errs.New("SECRET_NAME_NOT_DECLARED", http.StatusForbidden, codes.PermissionDenied, "密钥名不在调用方清单声明的范围内")
	errSecretInvalidName     = errs.New("SECRET_INVALID_NAME", http.StatusUnprocessableEntity, codes.InvalidArgument, "密钥名必须为非空的有效 UTF-8 且不含空字符")
	errSecretEmptyValue      = errs.New("SECRET_EMPTY_VALUE", http.StatusUnprocessableEntity, codes.InvalidArgument, "密钥值不能为空")
	errSecretExists          = errs.New("SECRET_ALREADY_EXISTS", http.StatusConflict, codes.AlreadyExists, "密钥已存在")
	errSecretNotFound        = errs.New("SECRET_NOT_FOUND", http.StatusNotFound, codes.NotFound, "密钥不存在")
)

// NewSecrets 提供按调用方清单授权的内存密钥服务，每次启动从空状态开始。
func NewSecrets() sdk.Plugin { return secretsPlugin{} }

type secretsPlugin struct{}

func (secretsPlugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "secrets", Version: "0.0.0", DisplayName: "测试密钥",
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: secretsv1.SecretService_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName}},
	}
}

func (secretsPlugin) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得内核插件服务: %w", err)
	}
	secretsv1.RegisterSecretServiceServer(host, &secretsServer{
		plugins: kernelv1.NewPluginServiceClient(conn), values: make(map[secretKey][]byte),
	})
	return nil
}

type secretKey struct{ caller, name string }

type secretsServer struct {
	secretsv1.UnimplementedSecretServiceServer
	plugins kernelv1.PluginServiceClient
	mu      sync.Mutex
	values  map[secretKey][]byte
}

func (s *secretsServer) callerPermissions(ctx context.Context) (string, *kernelv1.Permissions, error) {
	id := sdk.CallerID(ctx)
	if id == "" {
		return "", nil, errSecretCallerRequired
	}
	response, err := s.plugins.GetPluginManifest(ctx, &kernelv1.GetPluginManifestRequest{PluginId: id})
	if status.Code(err) == codes.NotFound {
		return "", nil, errSecretCallerRequired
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

func (s *secretsServer) authorizeSecret(ctx context.Context, name string) (secretKey, error) {
	id, permissions, err := s.callerPermissions(ctx)
	if err != nil {
		return secretKey{}, err
	}
	if !canAccessSecret(permissions, name) {
		return secretKey{}, errSecretNameNotDeclared
	}
	return secretKey{caller: id, name: name}, nil
}

func validateSecretName(name string) error {
	if name == "" || !utf8.ValidString(name) || strings.IndexByte(name, 0) >= 0 {
		return errSecretInvalidName
	}
	return nil
}

func (s *secretsServer) CreateSecret(ctx context.Context, req *secretsv1.CreateSecretRequest) (*secretsv1.CreateSecretResponse, error) {
	if err := s.writeSecret(ctx, req.GetName(), req.GetValue(), true); err != nil {
		return nil, err
	}
	return &secretsv1.CreateSecretResponse{}, nil
}

func (s *secretsServer) UpdateSecret(ctx context.Context, req *secretsv1.UpdateSecretRequest) (*secretsv1.UpdateSecretResponse, error) {
	if err := s.writeSecret(ctx, req.GetName(), req.GetValue(), false); err != nil {
		return nil, err
	}
	return &secretsv1.UpdateSecretResponse{}, nil
}

func (s *secretsServer) writeSecret(ctx context.Context, name string, value []byte, create bool) error {
	if err := validateSecretName(name); err != nil {
		return err
	}
	if len(value) == 0 {
		return errSecretEmptyValue
	}
	key, err := s.authorizeSecret(ctx, name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, exists := s.values[key]
	switch {
	case create && exists:
		return errSecretExists
	case !create && !exists:
		return errSecretNotFound
	}
	s.values[key] = bytes.Clone(value)
	return nil
}

func (s *secretsServer) GetSecret(ctx context.Context, req *secretsv1.GetSecretRequest) (*secretsv1.GetSecretResponse, error) {
	if err := validateSecretName(req.GetName()); err != nil {
		return nil, err
	}
	key, err := s.authorizeSecret(ctx, req.GetName())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	value, exists := s.values[key]
	s.mu.Unlock()
	if !exists {
		return nil, errSecretNotFound
	}
	return &secretsv1.GetSecretResponse{Value: bytes.Clone(value)}, nil
}

func (s *secretsServer) DeleteSecret(ctx context.Context, req *secretsv1.DeleteSecretRequest) (*secretsv1.DeleteSecretResponse, error) {
	if err := validateSecretName(req.GetName()); err != nil {
		return nil, err
	}
	key, err := s.authorizeSecret(ctx, req.GetName())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.values[key]; !exists {
		return nil, errSecretNotFound
	}
	delete(s.values, key)
	return &secretsv1.DeleteSecretResponse{}, nil
}

func (s *secretsServer) ListSecrets(ctx context.Context, _ *secretsv1.ListSecretsRequest) (*secretsv1.ListSecretsResponse, error) {
	id, permissions, err := s.callerPermissions(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	s.mu.Lock()
	for key := range s.values {
		if key.caller == id && canAccessSecret(permissions, key.name) {
			names = append(names, key.name)
		}
	}
	s.mu.Unlock()
	slices.Sort(names)
	return &secretsv1.ListSecretsResponse{Names: names}, nil
}
