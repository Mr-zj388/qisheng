// Package storageserver 为存储插件和 plugintest.NewStorage 提供相同的存储契约实现。
package storageserver

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
)

// Server 的路径和只读文件句柄表仅属于当前存储实例。
type Server struct {
	storagev1.UnimplementedStorageServiceServer
	pluginsDir string
	plugins    kernelv1.PluginServiceClient
	mu         sync.Mutex
	handles    map[string]*grant
}

// Register 在宿主上注册存储服务。插件须在清单声明依赖只读的 PluginService。
func Register(host sdk.Host, dataDir string) error {
	root, err := filepath.Abs(dataDir)
	if err != nil {
		return fmt.Errorf("解析存储数据目录 %s: %w", dataDir, err)
	}
	conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	storagev1.RegisterStorageServiceServer(host, &Server{
		pluginsDir: filepath.Join(root, "plugins"),
		plugins:    kernelv1.NewPluginServiceClient(conn),
		handles:    make(map[string]*grant),
	})
	return nil
}

// GetPaths 创建并返回调用方自己的存储路径。
func (h *Server) GetPaths(ctx context.Context, _ *storagev1.GetPathsRequest) (*storagev1.GetPathsResponse, error) {
	// 调用方 ID 由内核校验并写入上下文。
	id := sdk.CallerID(ctx)
	if id == "" {
		return nil, errCallerRequired
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Join(h.pluginsDir, id)
	filesDir := filepath.Join(dir, "files")
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建插件 %q 的文件目录: %w", id, err)
	}
	return &storagev1.GetPathsResponse{
		DatabasePath: filepath.Join(dir, id+".db"),
		FilesDir:     filesDir,
	}, nil
}
