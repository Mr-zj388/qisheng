package desktop

import (
	"context"

	"golang.org/x/sys/windows"
)

func (r externalLinkRequest) dispatch(ctx context.Context, windowDone <-chan struct{}, post func(func()), open func(string) error) error {
	result := make(chan error, 1)
	post(func() {
		select {
		case <-windowDone:
			result <- windowUnavailable
		case <-ctx.Done():
			result <- windowUnavailable
		case <-r.ctx.Done():
			result <- r.ctx.Err()
		default:
			result <- open(r.url)
		}
	})
	// 消息循环可能在投递后退出，也可能因关停不再运行已排队的回调。
	select {
	case err := <-result:
		return err
	case <-windowDone:
		return windowUnavailable
	case <-ctx.Done():
		return windowUnavailable
	case <-r.ctx.Done():
		return r.ctx.Err()
	}
}

// openExternalLink 由已初始化 COM STA 的窗口线程调用。
func openExternalLink(target string) error {
	address, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, address, nil, nil, windows.SW_SHOWNORMAL)
}
