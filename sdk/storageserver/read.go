package storageserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
)

// bytes data 的字段标记占 1 字节，此处长度前缀最多占 3 字节。
const chunkBytes = 256*1024 - 4

func (s *Server) openBlob(owner, hash string) (*os.File, error) {
	// filestore 限制 files 下的访问，存储服务负责从数据目录到拥有方的路径。
	ownerDir := filepath.Join(s.pluginsDir, owner)
	for _, dir := range []string{s.pluginsDir, ownerDir} {
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, blobError(err)
		}
		if !info.IsDir() {
			return nil, blobError(fs.ErrPermission)
		}
	}
	store, err := filestore.Open(filepath.Join(ownerDir, "files"))
	if err != nil {
		return nil, blobError(err)
	}
	defer func() { _ = store.Close() }()
	file, err := store.Open(hash)
	return file, blobError(err)
}

func (s *Server) authorizeRead(ctx context.Context, token string) (*grant, error) {
	live, err := s.running(ctx)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	g := s.lookup(token, live)
	s.mu.Unlock()
	if g == nil || g.reader.id != sdk.CallerID(ctx) {
		return nil, errHandleDenied
	}
	return g, nil
}

// ReadBlob 每帧复核授权链和长度上限，流末校验总长度与哈希。调用方须等到正常流结束才能使用文件。
func (s *Server) ReadBlob(req *storagev1.ReadBlobRequest, stream storagev1.StorageService_ReadBlobServer) error {
	ctx := stream.Context()
	g, err := s.authorizeRead(ctx, req.GetHandle())
	if err != nil {
		return err
	}
	file, err := s.openBlob(g.owner.id, g.hash)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	sum := sha256.New()
	reader := io.TeeReader(file, sum)
	var total int64
	for {
		data := make([]byte, chunkBytes)
		n, err := reader.Read(data)
		if n > 0 {
			total += int64(n)
			if total > g.size {
				return blobError(filestore.ErrCorrupt)
			}
			if _, err := s.authorizeRead(ctx, g.token); err != nil {
				return err
			}
			if err := stream.Send(&storagev1.ReadBlobResponse{Data: data[:n]}); err != nil {
				return err
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("读取已授权文件: %w", err)
		}
	}
	if total != g.size || hex.EncodeToString(sum.Sum(nil)) != g.hash {
		return blobError(filestore.ErrCorrupt)
	}
	return nil
}
