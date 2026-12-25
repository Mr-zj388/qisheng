package mcp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/google/uuid"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const settingsWriteTimeout = 5 * time.Second

// 绑定信息只存在加密包内，不能由设置请求指定。
type storedCredentials struct {
	Origin string
	Auth   *mcpv1.Credentials
}

func credentialOrigin(raw string) string {
	if raw == "" {
		return "stdio"
	}
	u, _ := url.Parse(raw)
	return canonicalOrigin(u)
}

type handler struct {
	toolsv1.UnimplementedToolProviderServer
	host     sdk.Host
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
	info       *mcpv1.Server
	generation string
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	session    *protocol.ClientSession
	tools      []*toolsv1.ToolDefinition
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

func (h *handler) replace(id string, next *mcpv1.Server, generation string) {
	var current *server
	if next != nil {
		next.State = mcpv1.ConnectionState_CONNECTION_STATE_DISABLED
		if next.Config.GetEnabled() {
			next.State = mcpv1.ConnectionState_CONNECTION_STATE_CONNECTING
		}
		current = &server{info: proto.CloneOf(next), generation: generation}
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
	var bundle storedCredentials
	if next.HasCredentials {
		ctx, cancel := context.WithTimeout(current.ctx, settingsWriteTimeout)
		defer cancel()
		secret, err := h.secrets.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: credentialKey(id)})
		if err != nil || json.Unmarshal(secret.GetValue(), &bundle) != nil || bundle.Auth == nil ||
			bundle.Origin == "" || bundle.Origin != credentialOrigin(next.Config.Url) {
			h.failed(current, "无法读取凭据，请重新填写")
			close(current.done)
			return
		}
	} else {
		bundle = storedCredentials{Origin: credentialOrigin(next.Config.Url), Auth: &mcpv1.Credentials{}}
	}
	go h.run(current, bundle)
}

func (h *handler) writeCredentials(ctx context.Context, key string, previous, value []byte) error {
	if len(value) == 0 {
		_, err := h.secrets.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: key})
		if status.Code(err) == codes.NotFound {
			return nil
		}
		return err
	}
	if len(previous) > 0 {
		_, err := h.secrets.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: key, Value: value})
		if status.Code(err) != codes.NotFound {
			return err
		}
	}
	_, err := h.secrets.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: key, Value: value})
	return err
}

func (h *handler) createServer(ctx context.Context, req *mcpv1.CreateServerRequest) (*mcpv1.Server, error) {
	auth, err := validateSettings(req.Config, req.Credentials)
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成 MCP 服务 ID: %w", err)
	}
	s := &mcpv1.Server{Id: id.String(), Config: req.Config, HasCredentials: proto.Size(auth) > 0}
	rec := serverRecord{info: s, generation: rand.Text()}
	h.writes.Lock()
	defer h.writes.Unlock()
	if err := h.commitSettings(ctx, rec, auth, insertServer); err != nil {
		return nil, err
	}
	h.replace(s.Id, s, rec.generation)
	return s, nil
}

func (h *handler) updateServer(ctx context.Context, id string, req *mcpv1.UpdateServerRequest) error {
	auth, err := validateSettings(req.Config, req.Credentials)
	if err != nil {
		return err
	}
	h.writes.Lock()
	defer h.writes.Unlock()
	old := h.servers[id]
	if old == nil {
		return errServerMissing
	}
	has := old.info.HasCredentials
	if auth != nil {
		has = proto.Size(auth) > 0
	} else if has && credentialOrigin(old.info.Config.Url) != credentialOrigin(req.Config.Url) {
		return errCredentials
	}
	s := &mcpv1.Server{Id: id, Config: req.Config, HasCredentials: has}
	rec := serverRecord{info: s, generation: rand.Text()}
	if err := h.commitSettings(ctx, rec, auth, updateServer); err != nil {
		return err
	}
	h.replace(id, s, rec.generation)
	return nil
}

func (h *handler) deleteServer(ctx context.Context, id string) error {
	h.writes.Lock()
	defer h.writes.Unlock()
	old := h.servers[id]
	if old == nil {
		return errServerMissing
	}
	if err := h.commitSettings(ctx, serverRecord{info: old.info, generation: old.generation}, &mcpv1.Credentials{}, deleteServer); err != nil {
		return err
	}
	h.replace(id, nil, "")
	return nil
}

// 调用方持有 writes。写入开始后即使客户端断连也要完成提交，写库失败时恢复原凭据。
func (h *handler) commitSettings(ctx context.Context, rec serverRecord, auth *mcpv1.Credentials, write func(context.Context, *sqlite.DB, serverRecord) error) error {
	s := rec.info
	if err := ctx.Err(); err != nil {
		return err
	}
	retained, release := h.host.RetainRequester(ctx, 2*settingsWriteTimeout)
	defer release()
	writeCtx, cancel := context.WithTimeout(retained, settingsWriteTimeout)
	defer cancel()
	key := credentialKey(s.Id)
	var before, after []byte
	if auth != nil {
		if h.servers[s.Id] != nil {
			previous, err := h.secrets.GetSecret(writeCtx, &secretsv1.GetSecretRequest{Name: key})
			if err != nil && status.Code(err) != codes.NotFound {
				return fmt.Errorf("读取 MCP 凭据: %w", err)
			}
			before = previous.GetValue()
		}
		if proto.Size(auth) > 0 {
			data, err := json.Marshal(storedCredentials{Origin: credentialOrigin(s.Config.Url), Auth: auth})
			if err != nil {
				return fmt.Errorf("编码 MCP 凭据: %w", err)
			}
			after = data
		}
	}
	change := len(before) > 0 || len(after) > 0
	if change {
		if err := h.writeCredentials(writeCtx, key, before, after); err != nil {
			cleanup, stop := context.WithTimeout(retained, settingsWriteTimeout)
			defer stop()
			return fmt.Errorf("保存 MCP 凭据: %w", errors.Join(err, h.writeCredentials(cleanup, key, before, before)))
		}
	}
	if err := write(writeCtx, h.db, rec); err != nil {
		if change {
			cleanup, stop := context.WithTimeout(retained, settingsWriteTimeout)
			defer stop()
			err = errors.Join(err, h.writeCredentials(cleanup, key, after, before))
		}
		return fmt.Errorf("写入 MCP 服务: %w", err)
	}
	return nil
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
	h.replace(id, &mcpv1.Server{Id: id, Config: s.info.Config, HasCredentials: s.info.HasCredentials}, s.generation)
	return nil
}
