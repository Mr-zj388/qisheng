package filestore_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk/filestore"
)

const abcHash = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

func openStore(t *testing.T, dir string) *filestore.Store {
	t.Helper()
	store, err := filestore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func TestPutAndOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "files")
	store := openStore(t, dir)
	hash, err := store.Put(strings.NewReader("abc"))
	if err != nil || hash != abcHash {
		t.Fatalf("写入 abc 得到 %s，错误 %v", hash, err)
	}
	file, err := openStore(t, dir).Open(hash)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if data, err := io.ReadAll(file); err != nil || string(data) != "abc" {
		t.Fatalf("重新打开后读取 %q，错误 %v", data, err)
	}
}

func TestVerifyMissingAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	if err := store.Verify(abcHash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("缺失文件应返回 fs.ErrNotExist，得到 %v", err)
	}
	if _, err := store.Put(strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ba", abcHash), []byte("abd"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(abcHash); !errors.Is(err, filestore.ErrCorrupt) {
		t.Fatalf("内容被改写应返回 ErrCorrupt，得到 %v", err)
	}
	f, err := store.Open(abcHash)
	if err != nil {
		t.Fatalf("Open 不应预读文件: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(abcHash); err != nil {
		t.Fatalf("正确内容应能修复损坏的副本: %v", err)
	}
}

func TestConcurrentPutDeduplicates(t *testing.T) {
	dir := t.TempDir()
	stores := []*filestore.Store{openStore(t, dir), openStore(t, dir)}
	start := make(chan struct{})
	var writers sync.WaitGroup
	for i := range 16 {
		writers.Go(func() {
			<-start
			store := stores[i%len(stores)]
			hash, err := store.Put(strings.NewReader("abc"))
			if err != nil || hash != abcHash {
				t.Errorf("并发写入得到 %s，错误 %v", hash, err)
				return
			}
			if err := store.Verify(hash); err != nil {
				t.Errorf("写入返回后应立即可读: %v", err)
			}
		})
	}
	close(start)
	writers.Wait()
	file, err := stores[1].Open(abcHash)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	before, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stores[0].Put(strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(filepath.Join(dir, "ba", abcHash))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("重复内容应复用原文件，错误 %v", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("去重后仅应保留一个文件，得到 %v，错误 %v", entries, err)
	}
	if entries, err := os.ReadDir(filepath.Join(dir, "ba")); err != nil || len(entries) != 1 {
		t.Fatalf("哈希前缀目录应仅保留一个文件，得到 %v，错误 %v", entries, err)
	}
}

func TestCleanup(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, err := store.Put(reader)
		reader.CloseWithError(err)
		done <- err
	}()
	if _, err := writer.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	visible := store.Verify(abcHash)
	writer.CloseWithError(io.ErrUnexpectedEOF)
	if !errors.Is(visible, fs.ErrNotExist) || !errors.Is(<-done, io.ErrUnexpectedEOF) {
		t.Fatal("不能发布未完成的写入，且应返回来源错误")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("写入失败后临时文件未清理: %v，错误 %v", entries, err)
	}
	if _, err := store.Put(strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(abcHash); err != nil {
		t.Fatal(err)
	}
	if err := store.Verify(abcHash); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("清理后文件仍存在: %v", err)
	}
}

func TestRejectInvalidHashes(t *testing.T) {
	store := openStore(t, t.TempDir())
	for _, hash := range []string{"", ".", "..", "../" + abcHash, "./" + abcHash, "dir\\" + abcHash,
		abcHash[:63], abcHash + "0", strings.ToUpper(abcHash), "g" + abcHash[1:], abcHash[:63] + ":", abcHash + "\x00"} {
		if err := store.Verify(hash); !errors.Is(err, filestore.ErrInvalidHash) {
			t.Errorf("校验时未拒绝非法哈希 %q: %v", hash, err)
		}
		if err := store.Delete(hash); !errors.Is(err, filestore.ErrInvalidHash) {
			t.Errorf("删除时未拒绝非法哈希 %q: %v", hash, err)
		}
	}
}

func TestRejectSymlinks(t *testing.T) {
	dir := t.TempDir()
	store := openStore(t, dir)
	outside := filepath.Join(t.TempDir(), "private")
	if err := os.WriteFile(outside, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "ba"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "ba", abcHash)); err != nil {
		t.Skipf("当前环境无法创建符号链接: %v", err)
	}
	if err := store.Verify(abcHash); err == nil {
		t.Error("不能读取指向目录外的文件")
	}
	if _, err := store.Put(strings.NewReader("abc")); err == nil {
		t.Error("不能写入符号链接位置")
	}
	if err := store.Delete(abcHash); err == nil {
		t.Error("不能按哈希删除符号链接")
	}
	if data, err := os.ReadFile(outside); err != nil || string(data) != "abc" {
		t.Fatalf("目录外的文件受影响: %v", err)
	}
	link := filepath.Join(t.TempDir(), "files")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if linked, err := filestore.Open(link); err == nil {
		_ = linked.Close()
		t.Error("不能将符号链接作为文件目录")
	}
}
