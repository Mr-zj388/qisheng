// Package testpath 为使用本机套接字的测试提供短临时路径。
package testpath

import (
	"os"
	"testing"
)

// TempDir 创建一个路径长度不受测试名称影响的临时目录。
func TempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "qisheng-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}
