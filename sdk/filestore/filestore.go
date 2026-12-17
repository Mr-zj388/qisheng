// Package filestore 在插件私有的 files 目录中以 SHA-256 小写十六进制哈希存取文件。
package filestore

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// ErrCorrupt 表示磁盘内容与文件名中的哈希不符。
var ErrCorrupt = errors.New("文件内容与哈希不符")

// ErrInvalidHash 表示输入不是规范的小写 SHA-256 十六进制字符串。
var ErrInvalidHash = errors.New("无效的 SHA-256 哈希")

var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Store 持有目录句柄，可供多个 goroutine 同时使用。
type Store struct {
	root *os.Root
}

// Open 打开插件私有文件目录，不存在时创建。使用完须调用 Close。
func Open(filesDir string) (*Store, error) {
	if err := os.MkdirAll(filesDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建文件目录 %s: %w", filesDir, err)
	}
	filesDir = filepath.Clean(filesDir)
	info, err := os.Lstat(filesDir)
	if err != nil {
		return nil, fmt.Errorf("检查文件目录 %s: %w", filesDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("需要真实文件目录 %s: %w", filesDir, fs.ErrPermission)
	}
	root, err := os.OpenRoot(filesDir)
	if err != nil {
		return nil, fmt.Errorf("打开文件目录 %s: %w", filesDir, err)
	}
	return &Store{root: root}, nil
}

// Close 释放目录句柄，不影响已打开的文件。
func (s *Store) Close() error {
	return s.root.Close()
}

// Put 流式写入并返回内容哈希。临时文件落盘后才发布到哈希前两位对应的子目录。
func (s *Store) Put(src io.Reader) (string, error) {
	name := ".filestore-" + rand.Text()
	tmp, err := s.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", fmt.Errorf("创建临时文件 %s: %w", name, err)
	}
	defer func() { _ = s.root.Remove(name) }()
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(tmp, sum), src)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", fmt.Errorf("写入临时文件 %s: %w", name, err)
	}
	hash := hex.EncodeToString(sum.Sum(nil))
	if err := s.root.Mkdir(hash[:2], 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("创建哈希子目录 %s: %w", hash[:2], err)
	}
	if err := s.Verify(hash); err == nil {
		return hash, nil
	} else if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, ErrCorrupt) {
		return "", err
	}
	if err := s.root.Rename(name, filepath.Join(hash[:2], hash)); err != nil {
		// Windows 可能拒绝覆盖另一写方刚发布且正被读取的文件。
		if s.Verify(hash) == nil {
			return hash, nil
		}
		return "", fmt.Errorf("发布文件 %s: %w", hash, err)
	}
	return hash, nil
}

func (s *Store) filePath(hash string) (string, error) {
	if !hashPattern.MatchString(hash) {
		return "", ErrInvalidHash
	}
	dir, err := s.root.Lstat(hash[:2])
	if err != nil {
		return "", fmt.Errorf("检查哈希子目录 %s: %w", hash[:2], err)
	}
	if !dir.IsDir() {
		return "", fmt.Errorf("需要真实哈希子目录 %s: %w", hash[:2], fs.ErrPermission)
	}
	path := filepath.Join(hash[:2], hash)
	info, err := s.root.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("检查文件 %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("需要普通文件 %s: %w", path, fs.ErrPermission)
	}
	return path, nil
}

// Open 只读打开文件，不预读内容。调用方负责关闭，缺失时返回 fs.ErrNotExist。
func (s *Store) Open(hash string) (*os.File, error) {
	path, err := s.filePath(hash)
	if err != nil {
		return nil, err
	}
	return s.root.Open(path)
}

// Verify 读取整个文件校验 SHA-256，内容不符时返回 ErrCorrupt。
func (s *Store) Verify(hash string) error {
	f, err := s.Open(hash)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return fmt.Errorf("校验文件 %s: %w", hash, err)
	}
	if hex.EncodeToString(sum.Sum(nil)) != hash {
		return fmt.Errorf("%s: %w", hash, ErrCorrupt)
	}
	return nil
}

// Delete 删除指定内容。插件应先确认不再有引用，文件缺失时返回 fs.ErrNotExist。
func (s *Store) Delete(hash string) error {
	path, err := s.filePath(hash)
	if err != nil {
		return err
	}
	return s.root.Remove(path)
}
