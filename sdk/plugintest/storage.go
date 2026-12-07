package plugintest

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"google.golang.org/grpc/codes"
)

// NewStorage 在测试提供的临时数据目录中分配插件专属路径。
// 数据库由调用方通过 sdk/sqlite.Open 创建。重启测试可以复用同一个目录。
func NewStorage(dataDir string) sdk.Plugin { return storagePlugin{dataDir: dataDir} }

type storagePlugin struct{ dataDir string }

func (storagePlugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "storage", Version: "0.0.0", DisplayName: "测试存储",
		Provides: []*kernelv1.ServiceProvision{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
	}
}

func (p storagePlugin) Start(_ context.Context, host sdk.Host) error {
	root, err := filepath.Abs(p.dataDir)
	if err != nil {
		return fmt.Errorf("解析测试存储的数据目录: %w", err)
	}
	storagev1.RegisterStorageServiceServer(host, &storageServer{pluginsDir: filepath.Join(root, "plugins")})
	return nil
}

type storageServer struct {
	storagev1.UnimplementedStorageServiceServer
	pluginsDir string
}

func (s *storageServer) GetPaths(ctx context.Context, _ *storagev1.GetPathsRequest) (*storagev1.GetPathsResponse, error) {
	id := sdk.CallerID(ctx)
	if id == "" {
		return nil, errs.New("STORAGE_CALLER_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "存储服务需要插件调用方身份")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Join(s.pluginsDir, id)
	filesDir := filepath.Join(dir, "files")
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建插件 %q 的文件目录: %w", id, err)
	}
	return &storagev1.GetPathsResponse{DatabasePath: filepath.Join(dir, id+".db"), FilesDir: filesDir}, nil
}
