//go:build e2e

package desktop

import "os"

func detectWebView2Version() (string, error) {
	if os.Getenv("QISHENG_E2E_WEBVIEW2_MISSING") == "1" {
		return "", nil
	}
	return "120.0.0.0", nil
}
