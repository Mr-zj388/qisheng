package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/filestore"
	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/google/uuid"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/protobuf/proto"
)

type handler struct {
	toolsv1.UnimplementedToolProviderServer
	ctx      context.Context
	db       *sqlite.DB
	logger   *slog.Logger
	client   *http.Client
	secrets  secretsv1.SecretServiceClient
	storage  storagev1.StorageServiceClient
	files    *filestore.Store
	imagesMu sync.Mutex
	expires  map[string]time.Time

	// 串行提交设置，目录读锁不跨数据库、密钥调用和网络操作。
	writes  sync.Mutex
	mu      sync.RWMutex
	servers map[string]*server
}

type server struct {
	info    *mcpv1.Server
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	session *protocol.ClientSession
	tools   []*toolsv1.ToolDefinition
}

func (h *handler) listServers() *mcpv1.ListServersResponse {
	h.mu.RLock()
	defer h.mu.RUnlock()
	result := &mcpv1.ListServersResponse{}
	for _, id := range slices.Sorted(maps.Keys(h.servers)) {
		result.Items = append(result.Items, proto.CloneOf(h.servers[id].info))
	}
	return result
}

func (h *handler) replace(id string, next *mcpv1.Server) {
	var current *server
	if next != nil {
		next.State = mcpv1.ConnectionState_CONNECTION_STATE_DISABLED
		if next.Config.GetEnabled() {
			next.State = mcpv1.ConnectionState_CONNECTION_STATE_CONNECTING
		}
		current = &server{info: proto.CloneOf(next)}
		current.ctx, current.cancel = context.WithCancel(h.ctx)
		current.done = make(chan struct{})
	}
	h.mu.Lock()
	old := h.servers[id]
	delete(h.servers, id)
	if current != nil {
		h.servers[id] = current
	}
	h.mu.Unlock()
	if old != nil {
		old.cancel()
		<-old.done
	}
	if current == nil {
		return
	}
	if !next.Config.GetEnabled() {
		close(current.done)
		return
	}
	// 在下一次设置写入前取得与当前地址配套的凭据。外部连接由后台独立维护。
	var auth mcpv1.Credentials
	if next.HasCredentials {
		secret, err := h.secrets.GetSecret(current.ctx, &secretsv1.GetSecretRequest{Name: credentialKey(id)})
		if err != nil || proto.Unmarshal(secret.GetValue(), &auth) != nil {
			h.failed(current, "无法读取凭据，请重新填写")
			close(current.done)
			return
		}
	}
	go h.run(current, &auth)
}

func (h *handler) writeCredentials(ctx context.Context, key string, exists bool, value []byte) error {
	switch {
	case len(value) == 0:
		if !exists {
			return nil
		}
		_, err := h.secrets.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: key})
		return err
	case exists:
		_, err := h.secrets.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: key, Value: value})
		return err
	default:
		_, err := h.secrets.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: key, Value: value})
		return err
	}
}

// 空 ID 表示创建，空请求表示删除。凭据变更后若写库失败，恢复旧凭据。
func (h *handler) save(ctx context.Context, id string, req *mcpv1.SaveServerRequest) (*mcpv1.Server, error) {
	h.writes.Lock()
	defer h.writes.Unlock()
	var old *mcpv1.Server
	if id == "" {
		uid, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("生成 MCP 服务 ID: %w", err)
		}
		id = uid.String()
	} else {
		prev := h.servers[id]
		if prev == nil {
			return nil, errServerMissing
		}
		old = prev.info
	}
	var next *mcpv1.Server
	has := old.GetHasCredentials()
	if req != nil {
		if has && req.Credentials == nil {
			from, _ := url.Parse(old.Config.Url)
			to, _ := url.Parse(req.Config.Url)
			if !sameOrigin(from, to) {
				return nil, errCredentials
			}
		}
		next = &mcpv1.Server{Id: id, Config: req.Config, HasCredentials: has}
	}
	var before, after []byte
	key := credentialKey(id)
	change := req == nil || req.Credentials != nil
	if change {
		if has {
			previous, err := h.secrets.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: key})
			if err != nil {
				return nil, fmt.Errorf("读取 MCP 凭据: %w", err)
			}
			before = previous.GetValue()
		}
		if req != nil {
			data, err := proto.Marshal(req.Credentials)
			if err != nil {
				return nil, fmt.Errorf("编码 MCP 凭据: %w", err)
			}
			after = data
			next.HasCredentials = len(after) > 0
		}
		if err := h.writeCredentials(ctx, key, has, after); err != nil {
			return nil, fmt.Errorf("保存 MCP 凭据: %w", err)
		}
	}
	if err := saveServer(ctx, h.db, id, next); err != nil {
		if change {
			err = errors.Join(err, h.writeCredentials(context.WithoutCancel(ctx), key, len(after) > 0, before))
		}
		return nil, fmt.Errorf("保存 MCP 服务: %w", err)
	}
	h.replace(id, next)
	return next, nil
}

func credentialKey(id string) string { return "mcp/" + id + "/credentials" }

func (h *handler) reconnect(id string) error {
	h.writes.Lock()
	defer h.writes.Unlock()
	s := h.servers[id]
	if s == nil {
		return errServerMissing
	}
	if !s.info.Config.GetEnabled() {
		return errDisabled
	}
	h.replace(id, &mcpv1.Server{Id: id, Config: s.info.Config, HasCredentials: s.info.HasCredentials})
	return nil
}
