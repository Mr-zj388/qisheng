package storage

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Mr-zj388/qisheng/sdk"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
)

type handler struct {
	storagev1.UnimplementedStorageServiceServer
	pluginsDir string
}

func (h *handler) GetPaths(ctx context.Context, _ *storagev1.GetPathsRequest) (*storagev1.GetPathsResponse, error) {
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
