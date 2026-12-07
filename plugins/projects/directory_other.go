//go:build !windows

package projects

import (
	"io/fs"
	"os"
)

func statLocalDirectory(directory string) (fs.FileInfo, error) {
	return os.Stat(directory)
}
