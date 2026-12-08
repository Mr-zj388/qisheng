package kernel

import (
	"context"
	"crypto/rand"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
)

const invalidRequesterHandleWarning = "请求者句柄无效、已过期或与插件实例不匹配，按系统请求者处理"
const cannotRetainRequesterWarning = "请求者句柄无效或已失效，无法保留，按系统请求者处理"

type requesterStore struct {
	mu      sync.Mutex
	entries map[string]*requesterEntry
}

type requesterEntry struct {
	handle     string
	instanceID uint64
	pluginID   string
	issuerID   string
	requester  *commonv1.Requester
	ctx        context.Context
	parent     *requesterEntry
	deadline   time.Time
	retained   bool
	revoked    bool
	timer      *time.Timer
	stopParent func() bool
}

func newRequesterStore() *requesterStore {
	return &requesterStore{entries: make(map[string]*requesterEntry)}
}

func (s *requesterStore) registerEntry(ctx context.Context, h *pluginHost, requester *commonv1.Requester) string {
	handle := rand.Text()
	entry := &requesterEntry{
		handle:     handle,
		instanceID: h.instanceID,
		pluginID:   h.id,
		issuerID:   h.id,
		requester:  proto.CloneOf(requester),
		ctx:        ctx,
	}
	s.mu.Lock()
	if h.ctx.Err() != nil || ctx.Err() != nil {
		s.mu.Unlock()
		return ""
	}
	s.entries[handle] = entry
	s.mu.Unlock()

	stop := context.AfterFunc(ctx, func() { s.revoke(handle) })
	s.mu.Lock()
	if entry.revoked {
		s.mu.Unlock()
		stop()
		return ""
	}
	entry.stopParent = stop
	s.mu.Unlock()
	if ctx.Err() != nil {
		s.revoke(handle)
		return ""
	}
	return handle
}

func (s *requesterStore) issueHop(target *pluginHost, requester *commonv1.Requester, parent *requesterEntry) string {
	handle := rand.Text()
	var deadline time.Time
	var issuerID string
	if parent != nil {
		deadline = parent.deadline
		issuerID = parent.issuerID
	}
	entry := &requesterEntry{
		handle:     handle,
		instanceID: target.instanceID,
		pluginID:   target.id,
		issuerID:   issuerID,
		requester:  proto.CloneOf(requester),
		parent:     parent,
		deadline:   deadline,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if target.ctx.Err() != nil || (parent != nil && !isActiveLocked(parent, time.Now())) {
		return ""
	}
	s.entries[handle] = entry
	return handle
}

func (s *requesterStore) resolve(instanceID uint64, handle string) (*commonv1.Requester, *requesterEntry, bool) {
	if handle == "" {
		return nil, nil, false
	}
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[handle]
	if !ok || entry.instanceID != instanceID || !isActiveLocked(entry, now) {
		return nil, nil, false
	}
	return proto.CloneOf(entry.requester), entry, true
}

func (s *requesterStore) retain(h *pluginHost, sourceHandle string, ttl time.Duration) (string, *commonv1.Requester, time.Time, bool) {
	now := time.Now()
	s.mu.Lock()
	source, ok := s.entries[sourceHandle]
	if !ok || source.instanceID != h.instanceID || !isActiveLocked(source, now) || h.ctx.Err() != nil {
		s.mu.Unlock()
		return "", nil, time.Time{}, false
	}
	deadline := now.Add(ttl)
	if !source.deadline.IsZero() && source.deadline.Before(deadline) {
		deadline = source.deadline
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		s.mu.Unlock()
		return "", nil, time.Time{}, false
	}
	handle := rand.Text()
	requester := proto.CloneOf(source.requester)
	entry := &requesterEntry{
		handle:     handle,
		instanceID: h.instanceID,
		pluginID:   h.id,
		issuerID:   source.issuerID,
		requester:  requester,
		deadline:   deadline,
		retained:   true,
	}
	entry.timer = time.AfterFunc(remaining, func() { s.reclaimExpired(handle, h.logger) })
	s.entries[handle] = entry
	s.mu.Unlock()
	return handle, proto.CloneOf(requester), deadline, true
}

func (s *requesterStore) release(instanceID uint64, handle string, logger *slog.Logger) {
	if handle == "" {
		return
	}
	s.mu.Lock()
	entry, ok := s.entries[handle]
	if !ok || entry.instanceID != instanceID || entry.revoked {
		s.mu.Unlock()
		return
	}
	entry.revoked = true
	timer := entry.timer
	stopParent := entry.stopParent
	retained := entry.retained
	kind := entry.requester.GetKind().String()
	delete(s.entries, handle)
	s.mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	if stopParent != nil {
		stopParent()
	}
	if retained && logger != nil {
		logger.Info("已释放保留的请求者", "requester_kind", kind)
	}
}

func (s *requesterStore) reclaimExpired(handle string, logger *slog.Logger) {
	s.mu.Lock()
	entry, ok := s.entries[handle]
	if !ok || entry.revoked {
		s.mu.Unlock()
		return
	}
	entry.revoked = true
	retained := entry.retained
	kind := entry.requester.GetKind().String()
	delete(s.entries, handle)
	s.mu.Unlock()
	if retained && logger != nil {
		logger.Info("已保留的请求者到期回收", "requester_kind", kind)
	}
}

func (s *requesterStore) revoke(handle string) {
	if handle == "" {
		return
	}
	s.mu.Lock()
	entry, ok := s.entries[handle]
	if !ok || entry.revoked {
		s.mu.Unlock()
		return
	}
	entry.revoked = true
	timer := entry.timer
	stopParent := entry.stopParent
	delete(s.entries, handle)
	s.mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	if stopParent != nil {
		stopParent()
	}
}

func (s *requesterStore) revokeInstance(instanceID uint64, logger *slog.Logger) {
	var timers []*time.Timer
	var stoppers []func() bool
	var reclaimed []string
	s.mu.Lock()
	for handle, entry := range s.entries {
		if entry.instanceID != instanceID {
			continue
		}
		entry.revoked = true
		if entry.timer != nil {
			timers = append(timers, entry.timer)
		}
		if entry.stopParent != nil {
			stoppers = append(stoppers, entry.stopParent)
		}
		if entry.retained {
			reclaimed = append(reclaimed, entry.requester.GetKind().String())
		}
		delete(s.entries, handle)
	}
	s.mu.Unlock()
	for _, timer := range timers {
		timer.Stop()
	}
	for _, stop := range stoppers {
		stop()
	}
	if logger != nil {
		for _, kind := range reclaimed {
			logger.Info("插件实例停止，回收已保留的请求者", "requester_kind", kind)
		}
	}
}

func isActiveLocked(entry *requesterEntry, now time.Time) bool {
	for cur := entry; cur != nil; cur = cur.parent {
		if cur.revoked {
			return false
		}
		if cur.ctx != nil && cur.ctx.Err() != nil {
			return false
		}
		if !cur.deadline.IsZero() && !cur.deadline.After(now) {
			return false
		}
	}
	return true
}

func (h *pluginHost) checkSetRequester(ctx context.Context, requester *commonv1.Requester) bool {
	if !h.canSetRequester {
		h.logger.WarnContext(ctx, "插件未声明设定请求者权限")
		return false
	}
	if !isValidRequester(requester) {
		h.logger.WarnContext(ctx, "忽略无效的请求者")
		return false
	}
	return true
}

func (h *pluginHost) WithRequester(ctx context.Context, requester *commonv1.Requester) context.Context {
	if !h.checkSetRequester(ctx, requester) {
		return ctx
	}
	if requester.GetKind() == commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
		return withIncomingIdentity(ctx, sdk.CallerID(ctx), systemRequester(), "")
	}
	handle := h.services.requesters.registerEntry(ctx, h, requester)
	if handle == "" {
		return withIncomingIdentity(ctx, sdk.CallerID(ctx), systemRequester(), "")
	}
	return withIncomingIdentity(ctx, sdk.CallerID(ctx), requester, handle)
}

func (h *pluginHost) RetainRequester(ctx context.Context, ttl time.Duration) (context.Context, func()) {
	base := context.WithoutCancel(ctx)
	handle, requester := h.retainRequester(ctx, incomingHandle(ctx), ttl)
	return withIncomingIdentity(base, sdk.CallerID(ctx), requester, handle), sync.OnceFunc(func() {
		h.services.requesters.release(h.instanceID, handle, h.logger)
	})
}

func (h *pluginHost) retainRequester(ctx context.Context, sourceHandle string, ttl time.Duration) (string, *commonv1.Requester) {
	if sourceHandle == "" {
		return "", systemRequester()
	}
	if ttl <= 0 {
		h.logger.WarnContext(ctx, "保留请求者的期限无效，按系统请求者处理")
		return "", systemRequester()
	}
	handle, requester, deadline, ok := h.services.requesters.retain(h, sourceHandle, ttl)
	if !ok {
		h.logger.WarnContext(ctx, cannotRetainRequesterWarning)
		return "", systemRequester()
	}
	h.logger.InfoContext(ctx, "已保留请求者", "requester_kind", requester.GetKind().String(), "deadline", deadline.UTC().Format(time.RFC3339Nano))
	return handle, requester
}

func systemRequester() *commonv1.Requester {
	return &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}
}

func incomingHandle(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ""
	}
	values := md.Get(sdk.IdentityRequesterHandleKey)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func stripIdentityMetadata(md metadata.MD) {
	for key := range md {
		if strings.HasPrefix(strings.ToLower(key), sdk.IdentityMetadataPrefix) {
			delete(md, key)
		}
	}
}

func withIncomingIdentity(ctx context.Context, callerID string, requester *commonv1.Requester, handle string) context.Context {
	var md metadata.MD
	if existing, ok := metadata.FromIncomingContext(ctx); ok {
		md = existing.Copy()
	} else {
		md = metadata.MD{}
	}
	stripIdentityMetadata(md)
	if callerID != "" {
		md.Set(sdk.IdentityCallerIDKey, callerID)
	}
	if requester != nil {
		if data, err := proto.Marshal(requester); err == nil {
			md.Set(sdk.IdentityRequesterKey, string(data))
		}
	}
	if handle != "" {
		md.Set(sdk.IdentityRequesterHandleKey, handle)
	}
	return metadata.NewIncomingContext(ctx, md)
}

func isValidRequester(requester *commonv1.Requester) bool {
	client := requester.GetClient()
	tokenID := requester.GetAccessTokenId()
	if requester.GetKind() == commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
		return client == commonv1.ClientKind_CLIENT_KIND_UNSPECIFIED && tokenID == ""
	}
	switch client {
	case commonv1.ClientKind_CLIENT_KIND_DESKTOP, commonv1.ClientKind_CLIENT_KIND_BROWSER,
		commonv1.ClientKind_CLIENT_KIND_CLI, commonv1.ClientKind_CLIENT_KIND_MCP:
	default:
		return false
	}
	switch requester.GetKind() {
	case commonv1.RequesterKind_REQUESTER_KIND_USER:
		return tokenID == ""
	case commonv1.RequesterKind_REQUESTER_KIND_ACCESS_TOKEN:
		return tokenID != ""
	default:
		return false
	}
}
