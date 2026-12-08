//go:build !windows

package kernel

import "os"

func replacePluginState(source, destination string) error {
	return os.Rename(source, destination)
}
