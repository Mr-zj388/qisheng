package egress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const settingsWriteTimeout = 10 * time.Second

type service struct {
	host            sdk.Host
	db              *sqlite.DB
	secrets         secretsv1.SecretServiceClient
	system          cachedSystemProxy
	readSystemProxy func() (SystemProxyConfig, error)
	logger          *slog.Logger
	// 设置和密钥分属两个插件，路由只读取一次完整的设置变更结果。
	mu sync.RWMutex
}

func (s *service) resolveRoute(ctx context.Context, target *url.URL) (*url.URL, error) {
	if isLoopback(normalizedHost(target.Hostname())) {
		return nil, nil
	}
	s.mu.RLock()
	current, err := readSettings(ctx, s.db)
	if err != nil || bypassesProxy(current.exceptions, target) {
		s.mu.RUnlock()
		return nil, err
	}
	switch current.mode {
	case egressv1.ProxyMode_PROXY_MODE_SYSTEM:
		s.mu.RUnlock()
		return s.system.resolve(ctx, target)
	case egressv1.ProxyMode_PROXY_MODE_MANUAL:
		defer s.mu.RUnlock()
		if current.username != "" {
			password, err := s.readPassword(ctx)
			if err != nil {
				return nil, err
			}
			current.proxy.User = url.UserPassword(current.username, password)
		}
		return current.proxy, nil
	default:
		s.mu.RUnlock()
		return nil, nil
	}
}

func (s *service) getSettings(ctx context.Context) (*egressv1.GetSettingsResponse, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	current, err := readSettings(ctx, s.db)
	if err != nil {
		return nil, err
	}
	names, err := s.secrets.ListSecrets(ctx, &secretsv1.ListSecretsRequest{})
	if err != nil {
		return nil, fmt.Errorf("读取代理密码状态: %w", err)
	}
	response := &egressv1.GetSettingsResponse{
		Mode: current.mode, ProxyUsername: current.username, Exceptions: current.exceptions,
		HasProxyPassword: slices.Contains(names.GetNames(), passwordName),
	}
	if current.proxy != nil {
		response.ProxyAddress = current.proxy.String()
	}
	if config, err := s.readSystemProxy(); err == nil {
		response.SystemProxy = systemProxySettings(config)
	} else {
		s.logger.WarnContext(ctx, "读取系统代理配置失败", "error_code", systemProxyErrorCode(err, "SYSTEM_PROXY_CONFIG_READ_FAILED"))
	}
	return response, nil
}

func (s *service) updateSettings(ctx context.Context, settings settings, password *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// 保存开始后显式保留请求者并允许事务收尾，避免浏览器取消请求恰好中断两个存储之间的提交。
	retainedCtx, releaseRequester := retainRequester(s.host, ctx, 2*settingsWriteTimeout)
	defer releaseRequester()
	writeCtx, cancel := context.WithTimeout(retainedCtx, settingsWriteTimeout)
	defer cancel()
	oldPassword, err := s.readPassword(writeCtx)
	if err != nil {
		return err
	}
	newPassword := oldPassword
	if password != nil {
		newPassword = *password
	}
	if settings.proxy != nil && settings.proxy.Scheme == "socks5" && len(newPassword) > 255 {
		return errInvalidCredentials
	}
	tx, err := s.db.Write.BeginTx(writeCtx, nil)
	if err != nil {
		return fmt.Errorf("开始写入出网设置: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := writeSettings(writeCtx, tx, settings); err != nil {
		return err
	}
	if err := s.writePassword(writeCtx, oldPassword, newPassword); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		recoveryCtx, cancel := context.WithTimeout(retainedCtx, settingsWriteTimeout)
		defer cancel()
		return errors.Join(fmt.Errorf("提交出网设置: %w", err), s.writePassword(recoveryCtx, newPassword, oldPassword))
	}
	s.system.clear()
	return nil
}

func retainRequester(host sdk.Host, ctx context.Context, ttl time.Duration) (context.Context, func()) {
	if host != nil {
		return host.RetainRequester(ctx, ttl)
	}
	return context.WithoutCancel(ctx), func() {}
}

func (s *service) readPassword(ctx context.Context) (string, error) {
	result, err := s.secrets.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: passwordName})
	if status.Code(err) == codes.NotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取代理密码: %w", err)
	}
	return string(result.GetValue()), nil
}

func (s *service) writePassword(ctx context.Context, oldPassword, newPassword string) error {
	var err error
	switch {
	case oldPassword == newPassword:
		return nil
	case newPassword == "":
		_, err = s.secrets.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: passwordName})
	case oldPassword == "":
		_, err = s.secrets.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: passwordName, Value: []byte(newPassword)})
	default:
		_, err = s.secrets.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: passwordName, Value: []byte(newPassword)})
	}
	if err != nil {
		return fmt.Errorf("保存代理密码: %w", err)
	}
	return nil
}
