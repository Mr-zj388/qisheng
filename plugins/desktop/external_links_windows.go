package desktop

import (
	"net/url"

	"golang.org/x/sys/windows"
)

// openNewWindowRequest 由已初始化 COM STA 的窗口线程调用。
func openNewWindowRequest(origin, source, target string) error {
	page, err := url.Parse(source)
	if err != nil || page.Scheme+"://"+page.Host != origin {
		return nil
	}
	link, err := url.Parse(target)
	if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.Hostname() == "" {
		return nil
	}
	address, err := windows.UTF16PtrFromString(link.String())
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, address, nil, nil, windows.SW_SHOWNORMAL)
}
