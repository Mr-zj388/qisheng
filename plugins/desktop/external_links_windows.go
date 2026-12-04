package desktop

import "golang.org/x/sys/windows"

// openExternalLink 由已初始化 COM STA 的窗口线程调用。
func openExternalLink(target string) error {
	address, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, address, nil, nil, windows.SW_SHOWNORMAL)
}
