package egress

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	systemProxySuccessTTL = 60 * time.Second
	systemProxyFailureTTL = 5 * time.Second
	systemProxyTimeout    = 5 * time.Second
)

// systemProxySource 按目的地解析系统路由。nil 代理和 nil 错误表示系统明确选择直连。
type systemProxySource interface {
	resolve(context.Context, *url.URL) (*url.URL, error)
}

var errNoSystemProxy = errors.New("系统未配置代理")

// SystemProxyConfig 是当前用户的 Windows 代理设置快照。
type SystemProxyConfig struct {
	AutoDetect bool
	PACURL     string
	Proxy      string
	Bypass     string
}

type platformProxy struct {
	readConfig func() (SystemProxyConfig, error)
	automatic  func(context.Context, *url.URL, string) (*url.URL, error)
}

func (p platformProxy) resolve(ctx context.Context, target *url.URL) (*url.URL, error) {
	config, err := p.readConfig()
	if err != nil {
		return nil, err
	}
	if config.PACURL != "" {
		proxy, pacErr := p.automatic(ctx, target, config.PACURL)
		if pacErr == nil {
			return proxy, nil
		}
		err = pacErr
	}
	if config.AutoDetect && ctx.Err() == nil {
		proxy, detectErr := p.automatic(ctx, target, "")
		if detectErr == nil {
			return proxy, nil
		}
		err = detectErr
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if config.Proxy != "" {
		if windowsProxyBypass(config.Bypass, target) {
			return nil, nil
		}
		return parseWindowsProxyList(config.Proxy, target.Scheme)
	}
	if err != nil {
		return nil, err
	}
	return nil, errNoSystemProxy
}

type proxyOrigin struct{ scheme, host, port string }

type systemProxyResult struct {
	proxy     *url.URL
	fallback  bool
	expiresAt time.Time
}

type cachedSystemProxy struct {
	source systemProxySource
	now    func() time.Time
	logger *slog.Logger

	mu         sync.Mutex
	results    map[proxyOrigin]systemProxyResult
	nextSweep  time.Time
	generation uint64
	pending    map[proxyOrigin]chan struct{}
}

func (s *cachedSystemProxy) resolve(ctx context.Context, target *url.URL) (*url.URL, error) {
	origin := proxyOrigin{target.Scheme, strings.ToLower(target.Hostname()), targetPort(target)}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if result, ok := s.results[origin]; ok && s.now().Before(result.expiresAt) {
			s.mu.Unlock()
			if result.fallback {
				return (environmentProxy{}).resolve(ctx, target)
			}
			return result.proxy, nil
		}
		pending := s.pending[origin]
		if pending == nil {
			// 同一来源共用一次解析，调用方可独立取消等待。
			pending = make(chan struct{})
			s.pending[origin] = pending
			go s.refresh(context.WithoutCancel(ctx), target, origin, s.generation)
		}
		s.mu.Unlock()
		select {
		case <-pending:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (s *cachedSystemProxy) refresh(ctx context.Context, target *url.URL, origin proxyOrigin, generation uint64) {
	lookup, cancel := context.WithTimeout(ctx, systemProxyTimeout)
	defer cancel()
	proxy, err := s.source.resolve(lookup, target)
	if lookup.Err() != nil {
		proxy, err = nil, lookup.Err()
	}
	ttl := systemProxySuccessTTL
	if err != nil && !errors.Is(err, errNoSystemProxy) {
		ttl = systemProxyFailureTTL
		s.logger.DebugContext(ctx, "系统代理解析失败，回退到环境变量", "error_code", systemProxyErrorCode(err, "SYSTEM_PROXY_RESOLUTION_FAILED"))
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	// 保存设置时可能已有解析在途，旧结果不能写入清空后的缓存。
	if generation == s.generation {
		now := s.now()
		if !now.Before(s.nextSweep) {
			for key, result := range s.results {
				if !now.Before(result.expiresAt) {
					delete(s.results, key)
				}
			}
			s.nextSweep = now.Add(systemProxyFailureTTL)
		}
		s.results[origin] = systemProxyResult{proxy: proxy, fallback: err != nil, expiresAt: now.Add(ttl)}
	}
	close(s.pending[origin])
	delete(s.pending, origin)
}

// 只取稳定的错误码。解析器返回的错误文本可能含代理地址或凭据。
func systemProxyErrorCode(err error, fallback string) string {
	if code, ok := errors.AsType[syscall.Errno](err); ok {
		return fmt.Sprintf("WIN32_%d", uint32(code))
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "SYSTEM_PROXY_TIMEOUT"
	}
	return fallback
}

func (s *cachedSystemProxy) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.results)
	s.generation++
}

type environmentProxy struct{}

func (environmentProxy) resolve(_ context.Context, target *url.URL) (*url.URL, error) {
	if bypassesProxy(proxyEnv("NO_PROXY"), target) {
		return nil, nil
	}
	name := "HTTP_PROXY"
	if target.Scheme == "https" {
		name = "HTTPS_PROXY"
	}
	raw := proxyEnv(name)
	if raw == "" {
		raw = proxyEnv("ALL_PROXY")
	}
	if raw == "" {
		return nil, nil
	}
	// 兼容 HTTP_PROXY=host:port 的常见写法。
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	proxy, err := parseProxy(raw, false)
	if err != nil {
		return nil, errInvalidEnvironmentProxy
	}
	return proxy, nil
}

func proxyEnv(name string) string {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" {
		value = strings.TrimSpace(os.Getenv(strings.ToLower(name)))
	}
	return value
}
