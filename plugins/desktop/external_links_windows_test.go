package desktop

import (
	"errors"
	"testing"
	"testing/synctest"
)

func TestExternalLinkStopsWaitingWhenWindowExitsBeforeDispatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		windowDone := make(chan struct{})
		posted := make(chan func(), 1)
		opened := make(chan string, 1)
		result := make(chan error, 1)
		request := externalLinkRequest{ctx: t.Context(), url: "https://example.test/"}
		go func() {
			result <- request.dispatch(t.Context(), windowDone, func(callback func()) {
				posted <- callback
			}, func(url string) error {
				opened <- url
				return nil
			})
		}()

		callback := <-posted
		synctest.Wait()
		close(windowDone)
		synctest.Wait()
		select {
		case err := <-result:
			if !errors.Is(err, windowUnavailable) {
				t.Fatalf("窗口退出时应报告不可用，得到 %v", err)
			}
		default:
			t.Fatal("窗口退出后仍在等待未执行的外链请求")
		}

		callback()
		select {
		case url := <-opened:
			t.Fatalf("退出后执行的回调不应打开 %s", url)
		default:
		}
	})
}
