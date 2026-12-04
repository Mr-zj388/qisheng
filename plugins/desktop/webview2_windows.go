//go:build !e2e

package desktop

import "github.com/wailsapp/go-webview2/webviewloader"

func detectWebView2Version() (string, error) {
	// 与 Wails 使用相同的版本查询。空路径表示查找系统安装的运行时。
	return webviewloader.GetAvailableCoreWebView2BrowserVersionString("")
}
