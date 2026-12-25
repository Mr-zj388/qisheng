package integration_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// 保留实际框架服务的权限和写入行为，只控制 RPC 写入与应答之间的时机。
type interceptedPlugin struct {
	sdk.Plugin
	sdk.Host
	wrap func(any) any
}

func (p *interceptedPlugin) Start(ctx context.Context, host sdk.Host) error {
	p.Host = host
	return p.Plugin.Start(ctx, p)
}
func (p *interceptedPlugin) RegisterService(desc *grpc.ServiceDesc, impl any) {
	p.Host.RegisterService(desc, p.wrap(impl))
}

type mcpSecrets struct {
	secretsv1.SecretServiceServer
	afterWrite func(context.Context) error
}

func (s mcpSecrets) UpdateSecret(ctx context.Context, req *secretsv1.UpdateSecretRequest) (*secretsv1.UpdateSecretResponse, error) {
	res, err := s.SecretServiceServer.UpdateSecret(ctx, req)
	if err == nil {
		err = s.afterWrite(ctx)
	}
	return res, err
}
func (s mcpSecrets) DeleteSecret(ctx context.Context, req *secretsv1.DeleteSecretRequest) (*secretsv1.DeleteSecretResponse, error) {
	res, err := s.SecretServiceServer.DeleteSecret(ctx, req)
	if err == nil {
		err = s.afterWrite(ctx)
	}
	return res, err
}

func TestMCPCredentialCommit(t *testing.T) {
	for _, tc := range []string{"取消 PUT", "取消 DELETE", "密钥已更新但应答失败"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var intercepted, leaked atomic.Bool
			secrets := &interceptedPlugin{Plugin: plugintest.NewSecrets(), wrap: func(impl any) any {
				return mcpSecrets{impl.(secretsv1.SecretServiceServer), func(rpc context.Context) error {
					if intercepted.Swap(true) {
						return nil
					}
					if tc == "密钥已更新但应答失败" {
						return errs.New("SECRET_UNAVAILABLE", 503, codes.Unavailable, "模拟密钥服务应答失败")
					}
					cancel()
					select {
					case <-rpc.Done():
						return rpc.Err()
					case <-time.After(200 * time.Millisecond):
						return nil
					}
				}}
			}}
			remote := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil)
			old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") == "Bearer new-secret" || r.URL.RawQuery != "" {
					leaked.Store(true)
				}
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(old.Close)
			next := httptest.NewServer(handler)
			t.Cleanup(next.Close)
			c := startMCPWith(t, plugintest.NewStorage(t.TempDir()), secrets, plugintest.WithHelper("mcp", nil))
			var saved mcpv1.Server
			initial := fmt.Sprintf(`{"config":{"name":"one","url":%q},"credentials":{"token":"old-secret"}}`, old.URL)
			change := fmt.Sprintf(`{"config":{"name":"two","url":%q},"credentials":{"token":"new-secret"}}`, next.URL+"?test-secret")
			c.request(t, "POST", "", initial, 201, &saved)
			ready := func(s *mcpv1.Server) bool { return s.State != mcpv1.ConnectionState_CONNECTION_STATE_CONNECTING }
			c.waitServer(t, saved.Id, ready)
			path := "/" + saved.Id
			if tc == "密钥已更新但应答失败" {
				c.request(t, "PUT", path, change, 503, nil)
			} else {
				method, body := "PUT", change
				if tc == "取消 DELETE" {
					method, body = "DELETE", ""
				}
				r := httptest.NewRequestWithContext(c.user(ctx), method, "/api/mcp/servers"+path, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				c.route.ServeHTTP(httptest.NewRecorder(), r)
			}
			if !intercepted.Load() {
				t.Fatal("没有在密钥写入后中断请求")
			}
			if tc == "取消 DELETE" {
				// 客户端会先于已开始的提交退出。等待删除完成，再确认重新登记后仍能修改和清除。
				deadline := time.Now().Add(3 * time.Second)
				for len(c.servers(t)) != 0 {
					if time.Now().After(deadline) {
						t.Fatal("取消请求后只删除了凭据，服务仍然存在")
					}
					time.Sleep(20 * time.Millisecond)
				}
				c.request(t, "POST", "", initial, 201, &saved)
				path = "/" + saved.Id
				c.request(t, "PUT", path, initial, 200, nil)
				c.request(t, "PUT", path, fmt.Sprintf(`{"config":{"name":"one","url":%q},"credentials":{}}`, old.URL), 200, nil)
				c.request(t, "DELETE", path, "", 200, nil)
				if len(c.servers(t)) != 0 {
					t.Fatal("删除未生效")
				}
				return
			}
			c.request(t, "POST", path+"/reconnect", "", 200, nil)
			s := c.waitServer(t, saved.Id, ready)
			if leaked.Load() {
				t.Fatal("旧地址收到了新地址的认证信息")
			}
			if tc == "取消 PUT" && (s.Config.Url != next.URL || s.State != mcpv1.ConnectionState_CONNECTION_STATE_CONNECTED) {
				t.Fatalf("客户端取消打断了已开始的提交，%v", s)
			}
			if tc == "密钥已更新但应答失败" && (s.Config.Url != old.URL || s.State != mcpv1.ConnectionState_CONNECTION_STATE_CONNECTED) {
				t.Fatalf("写密钥应答失败后应恢复原凭据并保持旧地址可重连，%v", s)
			}
		})
	}
}

type mcpStorage struct {
	storagev1.StorageServiceServer
	cancel  context.CancelFunc
	issued  chan func() error
	revoked chan struct{}
}

func (s *mcpStorage) IssueBlobHandle(ctx context.Context, req *storagev1.IssueBlobHandleRequest) (*storagev1.IssueBlobHandleResponse, error) {
	res, err := s.StorageServiceServer.IssueBlobHandle(ctx, req)
	if err != nil {
		return nil, err
	}
	// 用原始签发者的调用身份、文件和读方检查额度，保留真实存储服务的全部约束。
	s.issued <- func() error {
		_, err := s.StorageServiceServer.IssueBlobHandle(context.WithoutCancel(ctx), req)
		return err
	}
	s.cancel()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(200 * time.Millisecond):
		return res, nil
	}
}

func (s *mcpStorage) RevokeBlobHandle(ctx context.Context, req *storagev1.RevokeBlobHandleRequest) (*storagev1.RevokeBlobHandleResponse, error) {
	res, err := s.StorageServiceServer.RevokeBlobHandle(ctx, req)
	if err == nil && sdk.CallerID(ctx) == "mcp" {
		select {
		case s.revoked <- struct{}{}:
		default:
		}
	}
	return res, err
}

func TestMCPCancelDuringImageGrant(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	storage := &mcpStorage{cancel: cancel, issued: make(chan func() error, 1), revoked: make(chan struct{}, 1)}
	p := &interceptedPlugin{Plugin: plugintest.NewStorage(t.TempDir()), wrap: func(impl any) any {
		storage.StorageServiceServer = impl.(storagev1.StorageServiceServer)
		return storage
	}}
	remote := pictureServer()
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return remote }, nil))
	t.Cleanup(ts.Close)
	c := startMCPWith(t, p, plugintest.NewSecrets(), plugintest.WithHelper("mcp", nil))
	var saved mcpv1.Server
	c.request(t, "POST", "", fmt.Sprintf(`{"config":{"name":"photo","url":%q}}`, ts.URL), 201, &saved)
	c.waitServer(t, saved.Id, func(s *mcpv1.Server) bool { return len(s.Tools) == 1 })
	_, err := c.CallTool(c.user(ctx), &toolsv1.CallToolRequest{Call: &toolsv1.ToolCall{CallId: "photo", Name: "mcp__photo__picture", RawArguments: "{}"}})
	if status.Code(err) != codes.Canceled {
		t.Fatalf("未在签发后取消调用，%v", err)
	}
	issue := <-storage.issued
	select {
	case <-storage.revoked:
	case <-time.After(3 * time.Second):
		t.Error("MCP 没有主动吊销句柄")
	}
	for i := 0; i < 1024; i++ {
		if err := issue(); err != nil {
			t.Fatalf("只恢复了 %d/1024 个名额，%v", i, err)
		}
	}
}

func TestMCPMissingCredentials(t *testing.T) {
	dir := t.TempDir()
	var ids []string
	const create = `{"config":{"name":"demo","enabled":false,"url":"https://example.org"},"credentials":{"token":"test-secret"}}`
	t.Run("模拟删除密钥后未能写库", func(t *testing.T) {
		c := startMCP(t, dir)
		for range 3 {
			var s mcpv1.Server
			c.request(t, "POST", "", create, 201, &s)
			ids = append(ids, "/"+s.Id)
		}
	})
	// 存储目录重用，内存密钥服务重新启动后为空。
	t.Run("重新填写、清空和删除", func(t *testing.T) {
		if len(ids) != 3 {
			t.Fatal("准备测试配置失败")
		}
		c := startMCP(t, dir)
		c.request(t, "PUT", ids[0], create, 200, nil)
		c.request(t, "PUT", ids[1], `{"config":{"name":"demo","enabled":false,"url":"https://example.org"},"credentials":{}}`, 200, nil)
		c.request(t, "DELETE", ids[2], "", 200, nil)
		list := c.servers(t)
		if len(list) != 2 || !list[0].HasCredentials || list[1].HasCredentials {
			t.Fatal(list)
		}
	})
}
