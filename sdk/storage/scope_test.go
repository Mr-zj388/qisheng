package storage_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestScopeIssueAndRevoke(t *testing.T) {
	f := setup(t, []byte("附件"))
	ctx := t.Context()
	scope := storage.NewClient(f.owner, slog.Default()).NewScope()
	before := time.Now()
	grant, err := scope.Issue(ctx, f.hash, f.reader.id, time.Minute)
	if err != nil || grant.SizeBytes != 6 || grant.ExpiresAt.Before(before.Add(time.Minute)) || grant.ExpiresAt.After(time.Now().Add(time.Minute)) {
		t.Fatalf("签发的大小或到期时间有误：%d，%v，%v", grant.SizeBytes, grant.ExpiresAt, err)
	}
	reader := storage.NewClient(f.reader, slog.Default())
	if data, err := reader.ReadBytes(ctx, grant.Handle, grant.SizeBytes); err != nil || string(data) != "附件" {
		t.Fatalf("签发后文件不可读：%v", err)
	}
	scope.RevokeAll()
	scope.RevokeAll()
	if _, err := reader.ReadBytes(ctx, grant.Handle, grant.SizeBytes); err == nil {
		t.Error("吊销后文件仍可读")
	}
}

func TestScopeDelegateAndDisarm(t *testing.T) {
	f := setup(t, []byte("附件"))
	ctx := t.Context()
	owner := storage.NewClient(f.owner, slog.Default()).NewScope()
	defer owner.RevokeAll()
	parent, err := owner.Issue(ctx, f.hash, f.reader.id, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	reader := storage.NewClient(f.reader, slog.Default()).NewScope()
	reader.Track(parent.Handle)
	child, err := reader.Delegate(ctx, parent.Handle, f.leaf.id, time.Hour)
	if err != nil || !child.ExpiresAt.Equal(parent.ExpiresAt) || child.SizeBytes != parent.SizeBytes {
		t.Fatalf("转授应沿用父授权的到期时间和大小：%v", err)
	}
	reader.Disarm()
	reader.RevokeAll()
	leaf := storage.NewClient(f.leaf, slog.Default())
	if data, err := leaf.ReadBytes(ctx, child.Handle, 6); err != nil || string(data) != "附件" {
		t.Fatalf("交接后图片不可读：%v", err)
	}
	inbound := leaf.NewScope()
	inbound.Track(child.Handle)
	inbound.RevokeAll()
	if _, err := leaf.ReadBytes(ctx, child.Handle, 6); err == nil {
		t.Error("读方回收后仍可使用入站句柄")
	}
}

func TestScopeDoesNotExtendSubmillisecondTTL(t *testing.T) {
	f := setup(t, []byte("附件"))
	owner := storage.NewClient(f.owner, slog.Default()).NewScope()
	reader := storage.NewClient(f.reader, slog.Default()).NewScope()
	defer owner.RevokeAll()
	defer reader.RevokeAll()
	parent := f.issue(t)
	reader.Track(parent)
	for _, ttl := range []time.Duration{-time.Nanosecond, time.Microsecond} {
		if _, err := owner.Issue(t.Context(), f.hash, f.reader.id, ttl); err == nil {
			t.Errorf("签发不应将 %v 截为默认有效期", ttl)
		}
		if _, err := reader.Delegate(t.Context(), parent, f.leaf.id, ttl); err == nil {
			t.Errorf("转授不应将 %v 截为父句柄剩余有效期", ttl)
		}
	}
}

type failingRPC struct {
	storagev1.StorageServiceClient
	secret      string
	delegations int
	failure     error
}

func (c *failingRPC) IssueBlobHandle(context.Context, *storagev1.IssueBlobHandleRequest, ...grpc.CallOption) (*storagev1.IssueBlobHandleResponse, error) {
	return nil, c.failure
}

func (c *failingRPC) DelegateBlobHandle(context.Context, *storagev1.DelegateBlobHandleRequest, ...grpc.CallOption) (*storagev1.DelegateBlobHandleResponse, error) {
	c.delegations++
	return nil, c.failure
}

func (c *failingRPC) RevokeBlobHandle(ctx context.Context, req *storagev1.RevokeBlobHandleRequest, opts ...grpc.CallOption) (*storagev1.RevokeBlobHandleResponse, error) {
	if req.GetHandle() == c.secret {
		return nil, c.failure
	}
	return c.StorageServiceClient.RevokeBlobHandle(ctx, req, opts...)
}

// 外层文案不含敏感内容，只有解包才能发现内部错误。
type hiddenFailure struct{ cause error }

func (hiddenFailure) Error() string   { return "请求失败" }
func (e hiddenFailure) Unwrap() error { return e.cause }

func sensitiveFailures(t *testing.T, handle, other string) map[string]error {
	t.Helper()
	st, err := status.New(codes.ResourceExhausted, "句柄过多").WithDetails(&errdetails.ErrorInfo{
		Reason: "LIMIT", Metadata: map[string]string{"handle": handle, "other": other},
	})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]error{
		"当前句柄":   status.Errorf(codes.PermissionDenied, "拒绝 %s", handle),
		"同批另一句柄": fmt.Errorf("拒绝 %s", other),
		"详情":     st.Err(),
		"内层错误":   hiddenFailure{fmt.Errorf("内部错误: %w", errors.New(handle))},
		"嵌套详情":   hiddenFailure{fmt.Errorf("内部错误: %w", st.Err())},
	}
}

func assertStorageError(t *testing.T, err error, code codes.Code, message string) {
	t.Helper()
	st, ok := status.FromError(err)
	if !ok || status.Code(err) != code || err.Error() != message || st.Message() != message {
		t.Errorf("应仅返回 %s 和固定文案 %s，实际状态 %s，错误类型 %T", code, message, status.Code(err), err)
	}
	if _, joined := err.(interface{ Unwrap() []error }); joined || errors.Unwrap(err) != nil || len(st.Details()) != 0 {
		t.Error("存储错误不得保留底层错误链或 gRPC 详情")
	}
}

func TestScopeRejectsEmptyDelegationAndRedactsFailures(t *testing.T) {
	f := setup(t, []byte("附件"))
	ctx := t.Context()
	bad, good := f.issue(t), f.issue(t)
	rpc := &failingRPC{StorageServiceClient: f.reader, secret: bad}
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	client := storage.NewClient(rpc, logger)
	scope := client.NewScope()
	for _, pair := range [][2]string{{"", f.leaf.id}, {bad, ""}, {" ", f.leaf.id}, {bad, " "}} {
		if _, err := scope.Delegate(ctx, pair[0], pair[1], 0); err == nil || strings.Contains(err.Error(), bad) {
			t.Error("应在本地拒绝缺少父句柄或读方的转授并返回脱敏错误")
		}
	}
	if rpc.delegations != 0 {
		t.Error("无效转授不应发送到服务端")
	}
	for name, failure := range sensitiveFailures(t, bad, good) {
		t.Run(name, func(t *testing.T) {
			log.Reset()
			rpc.failure = failure
			scope.Track(bad)
			scope.Track(bad)
			scope.Track(good)
			_, err := scope.Issue(ctx, f.hash, f.reader.id, 0)
			code := status.Code(failure)
			assertStorageError(t, err, code, "签发只读文件句柄失败")
			_, err = scope.Delegate(ctx, bad, f.leaf.id, 0)
			assertStorageError(t, err, code, "转授只读文件句柄失败")
			scope.RevokeAll()
			scope.RevokeAll()
			if strings.Count(log.String(), "level=WARN") != 1 || !strings.Contains(log.String(), "status="+code.String()) ||
				strings.Contains(log.String(), bad) || strings.Contains(log.String(), good) {
				t.Error("吊销失败仅应产生一次带状态码的脱敏警告")
			}
		})
	}
	if _, err := client.ReadBytes(ctx, good, 6); err == nil {
		t.Error("单次吊销失败不应影响其他句柄")
	}
}

// 在服务端完成签发与调用方收到回执之间取消，记录调用方实际交还的授权。
type cancelRPC struct {
	storagev1.StorageServiceClient
	cancel  context.CancelFunc
	granted string
	revoked []string
}

func (c *cancelRPC) IssueBlobHandle(ctx context.Context, req *storagev1.IssueBlobHandleRequest, opts ...grpc.CallOption) (*storagev1.IssueBlobHandleResponse, error) {
	res, err := c.StorageServiceClient.IssueBlobHandle(ctx, req, opts...)
	c.granted = res.GetHandle()
	c.cancel()
	return res, errors.Join(err, ctx.Err())
}

func (c *cancelRPC) DelegateBlobHandle(ctx context.Context, req *storagev1.DelegateBlobHandleRequest, opts ...grpc.CallOption) (*storagev1.DelegateBlobHandleResponse, error) {
	res, err := c.StorageServiceClient.DelegateBlobHandle(ctx, req, opts...)
	c.granted = res.GetHandle()
	c.cancel()
	return res, errors.Join(err, ctx.Err())
}

func (c *cancelRPC) RevokeBlobHandle(ctx context.Context, req *storagev1.RevokeBlobHandleRequest, opts ...grpc.CallOption) (*storagev1.RevokeBlobHandleResponse, error) {
	c.revoked = append(c.revoked, req.GetHandle())
	return c.StorageServiceClient.RevokeBlobHandle(ctx, req, opts...)
}

func TestScopeForwardDelegate(t *testing.T) {
	f := setup(t, []byte("附件"))
	parent := f.issue(t)
	leaf := storage.NewClient(f.leaf, slog.Default())
	for _, scenario := range []string{"正常返回", "回执前取消"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rpc := &cancelRPC{StorageServiceClient: f.reader, cancel: func() {}}
			if scenario == "回执前取消" {
				rpc.cancel = cancel
			}
			var log bytes.Buffer
			reader := storage.NewClient(rpc, slog.New(slog.NewTextHandler(&log, nil)))
			scope := reader.NewScope()
			// 父句柄由上游管理，不调用 Track。
			child, err := scope.Delegate(ctx, parent, f.leaf.id, 0)
			if scenario == "回执前取消" {
				if !errors.Is(err, context.Canceled) || child.Handle != "" {
					t.Fatalf("回执前取消应只返回取消错误，得到 %v", err)
				}
			} else if err != nil || child.Handle != rpc.granted {
				t.Fatalf("直接转授失败：%v", err)
			}
			if _, err := leaf.ReadBytes(t.Context(), rpc.granted, 6); err != nil {
				t.Fatalf("回收前子句柄不可读：%v", err)
			}
			scope.RevokeAll()
			if _, err := leaf.ReadBytes(t.Context(), rpc.granted, 6); status.Code(err) != codes.PermissionDenied {
				t.Errorf("回收后子句柄应失效，得到 %v", err)
			}
			if strings.Contains(log.String(), "level=WARN") {
				t.Error("直接转授方吊销子句柄不应有告警")
			}
			if data, err := reader.ReadBytes(t.Context(), parent, 6); err != nil || string(data) != "附件" {
				t.Errorf("父句柄应仍可供重试读取：%v", err)
			}
		})
	}
}

func TestScopeCancellationBeforeReceipt(t *testing.T) {
	f := setup(t, []byte("附件"))
	for _, op := range []string{"签发", "转授"} {
		t.Run(op, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			rpc := &cancelRPC{StorageServiceClient: f.owner, cancel: cancel}
			scope := storage.NewClient(rpc, slog.Default()).NewScope()
			reader := f.reader
			var grant storage.Grant
			var err error
			var registered []string
			if op == "签发" {
				grant, err = scope.Issue(ctx, f.hash, reader.id, 0)
			} else {
				rpc.StorageServiceClient = f.reader
				reader = f.leaf
				parent := f.issue(t)
				scope.Track(parent)
				registered = append(registered, parent)
				grant, err = scope.Delegate(ctx, parent, reader.id, 0)
			}
			if !errors.Is(err, context.Canceled) || grant.Handle != "" || rpc.granted == "" {
				t.Fatalf("已签发时取消应只返回取消错误，得到 %v", err)
			}
			c := storage.NewClient(reader, slog.Default())
			if _, err := c.ReadBytes(t.Context(), rpc.granted, 6); err != nil {
				t.Fatalf("服务端未实际签发：%v", err)
			}
			scope.RevokeAll()
			scope.RevokeAll()
			if !slices.Equal(rpc.revoked, append(registered, rpc.granted)) {
				t.Error("取消后应按登记顺序各吊销一次")
			}
			if _, err := c.ReadBytes(t.Context(), rpc.granted, 6); err == nil {
				t.Error("取消后句柄仍可读")
			}
		})
	}
}

func TestConcurrentScope(t *testing.T) {
	f := setup(t, []byte("附件"))
	ctx := t.Context()
	owner := storage.NewClient(f.owner, slog.Default()).NewScope()
	defer owner.RevokeAll()
	reader := storage.NewClient(f.reader, slog.Default()).NewScope()
	leaf := storage.NewClient(f.leaf, slog.Default())
	var children [12]string
	var wg sync.WaitGroup
	for i := range children {
		wg.Go(func() {
			parent, err := owner.Issue(ctx, f.hash, f.reader.id, 0)
			if err != nil {
				t.Error(err)
				return
			}
			reader.Track(parent.Handle)
			child, err := reader.Delegate(ctx, parent.Handle, f.leaf.id, 0)
			if err != nil {
				t.Error(err)
				return
			}
			children[i] = child.Handle
		})
	}
	wg.Wait()
	for range 4 {
		wg.Go(reader.RevokeAll)
	}
	wg.Wait()
	for _, handle := range children {
		if _, err := leaf.ReadBytes(ctx, handle, 6); err == nil {
			t.Error("并发登记的句柄未全部收回")
		}
	}
}

type stalledRPC struct{ storagev1.StorageServiceClient }

func (stalledRPC) IssueBlobHandle(ctx context.Context, _ *storagev1.IssueBlobHandleRequest, _ ...grpc.CallOption) (*storagev1.IssueBlobHandleResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (stalledRPC) RevokeBlobHandle(ctx context.Context, _ *storagev1.RevokeBlobHandleRequest, _ ...grpc.CallOption) (*storagev1.RevokeBlobHandleResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestScopeTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, timeout := range []time.Duration{5 * time.Second, 20 * time.Millisecond} {
			var options []storage.Option
			if timeout != 5*time.Second {
				options = append(options, storage.WithTimeout(timeout))
			}
			scope := storage.NewClient(stalledRPC{}, slog.New(slog.DiscardHandler), options...).NewScope()
			start := time.Now()
			_, err := scope.Issue(t.Context(), "hash", "reader", 0)
			if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != timeout {
				t.Fatalf("签发未按 %v 超时：%v", timeout, err)
			}
			scope.Track("first")
			scope.Track("second")
			start = time.Now()
			scope.RevokeAll()
			if time.Since(start) != timeout {
				t.Fatalf("整批回收未在 %v 内结束", timeout)
			}
		}
	})
}
