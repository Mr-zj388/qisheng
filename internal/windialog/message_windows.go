// Package windialog 提供不依赖 WebView2 的 Windows 原生对话框。
package windialog

import (
	"strings"

	"golang.org/x/sys/windows"
)

// Show 显示需要用户确认的奇胜消息。
func Show(message string, icon uint32) error {
	text, err := windows.UTF16PtrFromString(strings.ReplaceAll(message, "\x00", "\uFFFD"))
	if err != nil {
		return err
	}
	_, err = windows.MessageBox(0, text, windows.StringToUTF16Ptr("奇胜"), windows.MB_OK|windows.MB_SETFOREGROUND|icon)
	return err
}
