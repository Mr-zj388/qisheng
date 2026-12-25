// Package exa 通过 Exa 的 Streamable HTTP MCP 接口提供网页搜索。
package exa

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/egress"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	webv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/web/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const defaultEndpoint = "https://mcp.exa.ai/mcp"
const apiKeyName = "api_key"

//go:embed migrations
var migrations embed.FS

//go:embed all:site
var site embed.FS

type plugin struct{ version string }
type config struct {
	Endpoint string `json:"endpoint,omitempty" jsonschema:"Exa MCP 端点，默认为 https://mcp.exa.ai/mcp"`
}

// New 创建默认免密钥的 Exa 网页搜索提供方。
func New(version string) sdk.Plugin { return &plugin{version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	schema, err := jsonschema.For[config](nil)
	if err != nil {
		panic(err)
	}
	settings, err := sdk.ConfigSchema(schema)
	if err != nil {
		panic(err)
	}
	return &kernelv1.Manifest{Id: "exa", Version: p.version, DisplayName: "Exa", Description: "通过 Exa 搜索互联网", ConfigSchema: settings,
		Web: &kernelv1.WebManifest{
			Entry:    frontend.Entry("exa", site),
			Settings: []*kernelv1.WebSettingsSection{{Id: "exa", Label: "网页搜索（Exa）", ExportName: "ExaSettings"}},
		},
		Http:        &kernelv1.HTTPManifest{Enabled: true, ControlTokenPathPrefixes: []string{"/api/exa/"}},
		Permissions: &kernelv1.Permissions{SecretNames: []string{apiKeyName}},
		Provides:    []*kernelv1.ServiceProvision{{ServiceName: webv1.WebSearchProvider_ServiceDesc.ServiceName}, {ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: egressv1.EgressService_ServiceDesc.ServiceName},
			{ServiceName: secretsv1.SecretService_ServiceDesc.ServiceName},
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
		},
	}
}

type handler struct {
	webv1.UnimplementedWebSearchProviderServer
	db         *sqlite.DB
	secrets    secretsv1.SecretServiceClient
	host       sdk.Host
	client     *http.Client
	mcp        *mcp.Client
	shutdown   context.Context
	settingsMu sync.RWMutex
	mu         sync.Mutex
	endpoint   string
	session    *searchSession
	generation uint64
	closed     bool
	closing    sync.WaitGroup
}

func resolveEndpoint(endpoint string) (string, error) {
	if endpoint == "" {
		return defaultEndpoint, nil
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || strings.ContainsAny(endpoint, "?#") {
		return "", errInvalidEndpoint
	}
	// URL.Port 对省略端口和显式空端口都返回空串。
	if port := u.Port(); port != "" || strings.HasSuffix(u.Host, ":") {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return "", errInvalidEndpoint
		}
	}
	// 密钥可以在启动后设置，明文 HTTP 仅允许明确写出的回环地址。
	host := strings.TrimSuffix(u.Host, ":"+u.Port())
	if u.Scheme == "http" && !strings.EqualFold(host, "localhost") && host != "[::1]" {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is4() || !ip.IsLoopback() {
			return "", errInsecureEndpoint
		}
	}
	return endpoint, nil
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	var cfg config
	if err := host.Config(&cfg); err != nil {
		return fmt.Errorf("读取 Exa 配置: %w", err)
	}
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开 Exa 数据库: %w", err)
	}
	// 尚未保存端点时沿用配置文件，显式清空后使用官方默认值。
	var saved string
	if err := db.Read.QueryRowContext(ctx, "SELECT COALESCE((SELECT endpoint FROM settings WHERE id = 1), ?)", cfg.Endpoint).Scan(&saved); err != nil {
		return fmt.Errorf("读取 Exa 端点: %w", err)
	}
	endpoint, err := resolveEndpoint(saved)
	if err != nil {
		return err
	}
	client, err := egress.NewClient(host)
	if err != nil {
		return fmt.Errorf("创建 Exa 客户端: %w", err)
	}
	conn, err := host.Dependency(secretsv1.SecretService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得 Exa 密钥服务: %w", err)
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	shutdown, cancelShutdown := context.WithCancel(context.Background())
	h := &handler{host: host, db: db, secrets: secretsv1.NewSecretServiceClient(conn), endpoint: endpoint, client: client, mcp: mcp.NewClient(&mcp.Implementation{Name: "qisheng", Version: p.version}, nil), shutdown: shutdown}
	host.Defer(func() error {
		h.mu.Lock()
		h.closed = true
		s := h.session
		h.session = nil
		h.generation++
		h.mu.Unlock()
		cancelShutdown()
		if s != nil {
			// 卸载时宿主会取消出网依赖，远端 DELETE 可能已无法送达。
			if err := s.Close(); err != nil && !errors.Is(err, context.Canceled) && status.Code(err) != codes.Canceled {
				host.Logger().Warn("关闭 Exa 远端会话失败")
			}
		}
		h.closing.Wait()
		return nil
	})
	webv1.RegisterWebSearchProviderServer(host, h)
	httpx.RegisterRouteProvider(host, h)
	return nil
}
