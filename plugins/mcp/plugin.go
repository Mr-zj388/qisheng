// Package mcp 连接外部 MCP 服务，向工具注册表提供动态工具。
package mcp

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/egress"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"google.golang.org/protobuf/types/known/structpb"
)

//go:embed all:site
var site embed.FS

//go:embed migrations
var migrations embed.FS

type plugin struct{ version string }

// New 创建外部 MCP 客户端插件。
func New(version string) sdk.Plugin { return &plugin{version: version} }

func (p *plugin) Manifest() *kernelv1.Manifest {
	declaration, _ := structpb.NewStruct(map[string]any{"prefix": "mcp__"})
	return &kernelv1.Manifest{
		Id: "mcp", Version: p.version, DisplayName: "MCP 服务", Description: "连接本机和远程 MCP 服务，提供外部工具",
		Http:        &kernelv1.HTTPManifest{Enabled: true, ControlTokenPathPrefixes: []string{"/api/mcp/"}},
		Web:         &kernelv1.WebManifest{Entry: frontend.Entry("mcp", site), Settings: []*kernelv1.WebSettingsSection{{Id: "mcp", Label: "MCP 服务", ExportName: "McpSettings"}}},
		Permissions: &kernelv1.Permissions{SecretNamePrefixes: []string{"mcp/"}},
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
			{ServiceName: toolsv1.ToolProvider_ServiceDesc.ServiceName, Declaration: declaration},
		},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName},
			{ServiceName: secretsv1.SecretService_ServiceDesc.ServiceName},
			{ServiceName: egressv1.EgressService_ServiceDesc.ServiceName},
		},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	db, err := sqlite.Open(ctx, host, migrations)
	if err != nil {
		return fmt.Errorf("打开 MCP 数据库: %w", err)
	}
	conn, err := host.Dependency(secretsv1.SecretService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得密钥服务: %w", err)
	}
	client, err := egress.NewClient(host)
	if err != nil {
		return fmt.Errorf("创建 MCP 出网客户端: %w", err)
	}
	h := &handler{ctx: ctx, host: host, db: db, logger: host.Logger(), client: client, secrets: secretsv1.NewSecretServiceClient(conn), servers: make(map[string]*server)}
	store, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return fmt.Errorf("取得 MCP 存储服务: %w", err)
	}
	h.storage = storagev1.NewStorageServiceClient(store)
	paths, err := h.storage.GetPaths(ctx, &storagev1.GetPathsRequest{})
	if err != nil {
		return fmt.Errorf("取得 MCP 图片目录: %w", err)
	}
	h.files, err = filestore.Open(paths.GetFilesDir())
	if err != nil {
		return fmt.Errorf("打开 MCP 图片目录: %w", err)
	}
	host.Defer(h.files.Close)
	h.expires = make(map[string]time.Time)
	// 此目录只有临时图。实例重启后旧句柄已经失效，包括强杀前来不及清理的图片。
	err = fs.WalkDir(os.DirFS(paths.GetFilesDir()), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		hash := d.Name()
		if d.Type().IsRegular() && len(hash) == 64 && path == hash[:2]+"/"+hash {
			h.expires[hash] = time.Time{}
		}
		return nil
	})
	if err != nil {
		h.logger.WarnContext(ctx, "扫描上次的 MCP 临时图片失败", "error", err)
	}
	h.deleteExpiredImages(ctx, time.Now())
	host.Go(h.cleanImages)
	servers, err := findServers(ctx, db)
	if err != nil {
		return err
	}
	for _, rec := range servers {
		h.replace(rec.info.Id, rec.info, rec.generation)
	}
	host.Defer(func() error {
		for _, s := range h.servers {
			<-s.done
		}
		return nil
	})
	httpx.RegisterRouteProvider(host, h)
	toolsv1.RegisterToolProviderServer(host, h)
	return nil
}
