package storage

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"google.golang.org/grpc/status"
)

// Grant 是存储服务授予的短期读取权限，Handle 仅供内存传递，不得记录或持久化。
type Grant struct {
	Handle    string
	ExpiresAt time.Time
	SizeBytes int64
}

// Scope 管理一次操作中的句柄租约，支持并发登记。并行任务结束后由调用方统一回收。
type Scope struct {
	client  *Client
	mu      sync.Mutex
	handles []string
	// 保留本次调用的追踪信息。仅登记入站句柄时没有调用上下文。
	cleanupCtx context.Context
}

// NewScope 创建独立的租约集。调用方应立即 defer scope.RevokeAll()。
func (c *Client) NewScope() *Scope {
	return &Scope{client: c}
}

// Issue 为本插件的文件签发只读句柄。ttl 至少为一毫秒，零值使用服务端默认值。
// 即使调用被取消，收到的句柄也会先登记。如果内部有界超时到期，服务端已签发但客户端
// 未收到回执，则由句柄 TTL 与根句柄级联吊销兜底。
func (s *Scope) Issue(ctx context.Context, hash, readerPluginID string, ttl time.Duration) (Grant, error) {
	if ttl != 0 && ttl < time.Millisecond {
		return Grant{}, errInvalidTTL
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.client.timeout)
	defer cancel()
	res, err := s.client.rpc.IssueBlobHandle(callCtx, &storagev1.IssueBlobHandleRequest{
		Hash: hash, ReaderPluginId: readerPluginID, TtlMs: ttl.Milliseconds(),
	})
	if err != nil {
		return Grant{}, cmp.Or(ctx.Err(), callCtx.Err(), redact(err, "签发只读文件句柄失败"))
	}
	return s.register(ctx, Grant{Handle: res.GetHandle(), ExpiresAt: res.GetExpiresAt().AsTime(), SizeBytes: res.GetSizeBytes()})
}

// Delegate 仅将父句柄转授给相邻一跳（调用方向的直接下游，或结果回传方向的直接调用方）。
// ttl 至少为一毫秒，零值沿用父句柄到期时间。实际到期时间由服务端截短至不晚于父句柄。
// 正向转授时直接调用 Delegate，作用域结束时 RevokeAll 仅回收本次转授的子句柄，
// 上游管理的父句柄仍可供重试复用。
// 结果回传时先用 Track 登记入站父句柄，再调用 Delegate。整批成功返回前调用 Disarm
// 交接回收责任，失败时由 RevokeAll 吊销父句柄并级联回收子句柄。
// 如果内部有界超时到期，服务端已签发但客户端未收到回执，则由句柄 TTL 与根句柄级联吊销兜底。
func (s *Scope) Delegate(ctx context.Context, parentHandle, readerPluginID string, ttl time.Duration) (Grant, error) {
	if strings.TrimSpace(parentHandle) == "" || strings.TrimSpace(readerPluginID) == "" {
		return Grant{}, errMissingTarget
	}
	if ttl != 0 && ttl < time.Millisecond {
		return Grant{}, errInvalidTTL
	}
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.client.timeout)
	defer cancel()
	res, err := s.client.rpc.DelegateBlobHandle(callCtx, &storagev1.DelegateBlobHandleRequest{
		Handle: parentHandle, ReaderPluginId: readerPluginID, TtlMs: ttl.Milliseconds(),
	})
	if err != nil {
		return Grant{}, cmp.Or(ctx.Err(), callCtx.Err(), redact(err, "转授只读文件句柄失败"))
	}
	return s.register(ctx, Grant{Handle: res.GetHandle(), ExpiresAt: res.GetExpiresAt().AsTime(), SizeBytes: res.GetSizeBytes()})
}

func (s *Scope) register(ctx context.Context, g Grant) (Grant, error) {
	s.mu.Lock()
	s.handles = append(s.handles, g.Handle)
	s.cleanupCtx = ctx
	s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Grant{}, err
	}
	return g, nil
}

// Track 登记外部收到的句柄，忽略空句柄与重复登记。
func (s *Scope) Track(handle string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if handle != "" && !slices.Contains(s.handles, handle) {
		s.handles = append(s.handles, handle)
	}
}

func (s *Scope) take() ([]string, context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	handles, ctx := s.handles, s.cleanupCtx
	s.handles, s.cleanupCtx = nil, nil
	return handles, cmp.Or(ctx, context.Background())
}

// Disarm 交接全部已登记句柄的回收责任。仅在整批转授成功、即将返回上游前调用。
func (s *Scope) Disarm() {
	s.take()
}

// RevokeAll 一次性取出已登记的句柄，按登记顺序逐个吊销。重复调用无副作用，失败仅告警。
func (s *Scope) RevokeAll() {
	handles, ctx := s.take()
	if len(handles) == 0 {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.client.timeout)
	defer cancel()
	for _, handle := range handles {
		if _, err := s.client.rpc.RevokeBlobHandle(cleanup, &storagev1.RevokeBlobHandleRequest{Handle: handle}); err != nil {
			s.client.logger.WarnContext(cleanup, "吊销只读文件句柄失败", "status", status.Code(err))
		}
	}
}
