package storageserver

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultHandleTTL = 15 * time.Minute
	maxHandleTTL     = time.Hour
	maxDelegations   = 8
)

type instance struct {
	id         string
	generation uint32
}

// 每次转授只增加一个只读节点，沿父指针即可验证整条授权链。
type grant struct {
	token         string
	parent        *grant
	owner, reader instance
	hash          string
	size          int64
	expires       time.Time
}

// 同步查询避免停启事件尚未送达时误认新实例。内核每次重新加载都递增重启次数。
func (s *Server) running(ctx context.Context) (map[string]instance, error) {
	list, err := s.plugins.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
	if err != nil {
		return nil, fmt.Errorf("查询插件实例: %w", err)
	}
	live := make(map[string]instance)
	for _, p := range list.GetPlugins() {
		if p.GetState() == kernelv1.PluginState_PLUGIN_STATE_RUNNING {
			id := p.GetManifest().GetId()
			live[id] = instance{id, p.GetRestartCount()}
		}
	}
	return live, nil
}

// 调用方持有锁。任一祖先被吊销或其读方换代，整棵子树立即不可用。
func (s *Server) lookup(token string, live map[string]instance) *grant {
	g := s.handles[token]
	if g == nil || !time.Now().Before(g.expires) || live[g.owner.id] != g.owner {
		return nil
	}
	for hop := g; hop != nil; hop = hop.parent {
		if live[hop.reader.id] != hop.reader || s.handles[hop.token] == nil {
			return nil
		}
	}
	return g
}

// 调用方持有锁。派生授权与根句柄共享拥有方额度，失效的祖先及其后代均不占额度。
func (s *Server) save(g *grant, live map[string]instance) error {
	owned := 0
	for token, old := range s.handles {
		if s.lookup(token, live) == nil {
			delete(s.handles, token)
		} else if old.owner.id == g.owner.id {
			owned++
		}
	}
	if owned >= s.perOwnerLimit || len(s.handles) >= s.totalLimit {
		s.logger.Warn("只读文件句柄数量已达上限", "owner_plugin_id", g.owner.id, "owner_count", owned, "total_count", len(s.handles))
		return errHandleLimit
	}
	s.handles[g.token] = g
	return nil
}

// IssueBlobHandle 校验调用方私有文件，将授权绑定到拥有方和读方当前实例。
func (s *Server) IssueBlobHandle(ctx context.Context, req *storagev1.IssueBlobHandleRequest) (*storagev1.IssueBlobHandleResponse, error) {
	owner, reader := sdk.CallerID(ctx), req.GetReaderPluginId()
	if owner == "" {
		return nil, errCallerRequired
	}
	if strings.TrimSpace(reader) == "" {
		return nil, errReaderRequired
	}
	if req.GetTtlMs() < 0 || req.GetTtlMs() > maxHandleTTL.Milliseconds() {
		return nil, errInvalidTTL
	}
	ttl := time.Duration(req.GetTtlMs()) * time.Millisecond
	if ttl == 0 {
		ttl = defaultHandleTTL
	}
	file, err := s.openBlob(owner, req.GetHash())
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("获取文件大小: %w", err)
	}
	// 写方按顺序取得实例快照，避免用旧快照清理刚签发给新实例的句柄。
	s.mu.Lock()
	defer s.mu.Unlock()
	live, err := s.running(ctx)
	if err != nil {
		return nil, err
	}
	if live[reader].id == "" || live[owner].id == "" {
		return nil, errPluginUnavailable
	}
	g := &grant{
		token: rand.Text(), owner: live[owner], reader: live[reader], hash: req.GetHash(),
		size: info.Size(), expires: time.Now().Add(ttl),
	}
	if err := s.save(g, live); err != nil {
		return nil, err
	}
	return &storagev1.IssueBlobHandleResponse{Handle: g.token, ExpiresAt: timestamppb.New(g.expires), SizeBytes: g.size}, nil
}

// DelegateBlobHandle 仅允许当前读方转授，子句柄的到期时间不会晚于父句柄。
func (s *Server) DelegateBlobHandle(ctx context.Context, req *storagev1.DelegateBlobHandleRequest) (*storagev1.DelegateBlobHandleResponse, error) {
	reader := req.GetReaderPluginId()
	if strings.TrimSpace(reader) == "" {
		return nil, errReaderRequired
	}
	if req.GetTtlMs() < 0 {
		return nil, errInvalidTTL
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	live, err := s.running(ctx)
	if err != nil {
		return nil, err
	}
	parent := s.lookup(req.GetHandle(), live)
	if parent == nil || parent.reader.id != sdk.CallerID(ctx) {
		return nil, errHandleDenied
	}
	if live[reader].id == "" {
		return nil, errPluginUnavailable
	}
	depth := 0
	for hop := parent; hop != nil; hop = hop.parent {
		depth++
		if depth > maxDelegations || reader == hop.reader.id || reader == hop.owner.id {
			return nil, errInvalidDelegation
		}
	}
	expires := parent.expires
	if ms := req.GetTtlMs(); ms > 0 && ms < maxHandleTTL.Milliseconds() {
		if deadline := time.Now().Add(time.Duration(ms) * time.Millisecond); deadline.Before(expires) {
			expires = deadline
		}
	}
	g := &grant{
		token: rand.Text(), parent: parent, owner: parent.owner, reader: live[reader],
		hash: parent.hash, size: parent.size, expires: expires,
	}
	if err := s.save(g, live); err != nil {
		return nil, err
	}
	return &storagev1.DelegateBlobHandleResponse{Handle: g.token, ExpiresAt: timestamppb.New(g.expires), SizeBytes: g.size}, nil
}

// RevokeBlobHandle 吊销当前句柄及其派生授权，重复吊销已失效的句柄返回成功。
func (s *Server) RevokeBlobHandle(ctx context.Context, req *storagev1.RevokeBlobHandleRequest) (*storagev1.RevokeBlobHandleResponse, error) {
	live, err := s.running(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.lookup(req.GetHandle(), live); g != nil {
		caller := sdk.CallerID(ctx)
		if caller != g.owner.id && caller != g.reader.id && (g.parent == nil || caller != g.parent.reader.id) {
			return nil, errHandleDenied
		}
		delete(s.handles, g.token)
	}
	return &storagev1.RevokeBlobHandleResponse{}, nil
}
