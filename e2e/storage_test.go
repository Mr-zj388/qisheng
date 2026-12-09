//go:build e2e

package e2e

import (
	"testing"

	"go.yaml.in/yaml/v4"
)

func storageConfig(t *testing.T, dataDir string) map[string]yaml.Node {
	t.Helper()
	var node yaml.Node
	if err := node.Encode(map[string]string{"dataDir": dataDir}); err != nil {
		t.Fatal(err)
	}
	return map[string]yaml.Node{"storage": node}
}
