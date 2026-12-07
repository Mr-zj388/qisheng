package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"

	"github.com/Mr-zj388/qisheng/internal/windialog"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/w32"
	"golang.org/x/sys/windows"
)

var runWindow = runNativeWindow

func runNativeWindow(ctx context.Context, options windowOptions) error {
	if application.Get() != nil {
		return fmt.Errorf("桌面窗口已停止，请重新启动奇胜")
	}
	if err := os.MkdirAll(options.dataPath, 0o700); err != nil {
		return fmt.Errorf("创建 WebView2 数据目录: %w", err)
	}

	// 窗口创建和 Windows 消息循环必须使用同一条 OS 线程。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// WebView2 需要 STA。线程已初始化为 STA 时返回 S_FALSE，仍须成对释放。
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(windows.S_FALSE) {
		return fmt.Errorf("初始化 WebView2 的 COM 线程: %w", err)
	}
	defer windows.CoUninitialize()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	showError := func(err error) {
		options.logger.Error("桌面窗口出错", "error", err)
		if err := windialog.Show(fmt.Sprintf("桌面窗口出错：%v", err), windows.MB_ICONERROR); err != nil {
			options.logger.Error("显示桌面错误消息失败", "error", err)
		}
	}
	var hwnd uintptr
	windowClosed := make(chan struct{})
	app := application.New(application.Options{
		Name: "奇胜", Logger: options.logger, ErrorHandler: showError,
		DisableDefaultSignalHandler: true,
		Windows: application.WindowsOptions{
			WebviewUserDataPath:           options.dataPath,
			DisableQuitOnLastWindowClosed: true,
			WndProcInterceptor: func(handle uintptr, message uint32, _, _ uintptr) (uintptr, bool) {
				if handle == hwnd && message == w32.WM_NCDESTROY {
					hwnd = 0
					close(windowClosed)
				}
				return 0, false
			},
		},
	})
	done := make(chan struct{})
	startupFailure := make(chan error, 1)
	defer close(done)
	app.Event.OnApplicationEvent(events.Windows.ApplicationStarted, func(*application.ApplicationEvent) {
		var window *application.WebviewWindow
		var pickingDirectory bool // 只在窗口线程访问，包括原生对话框的嵌套消息循环。
		show := func() {
			application.InvokeAsync(func() {
				if ctx.Err() != nil {
					return
				}
				window.UnMinimise()
				window.Show()
				w32.SetForegroundWindow(w32.HWND(hwnd))
			})
		}
		application.InvokeSync(func() {
			if ctx.Err() != nil {
				return
			}
			window = app.Window.NewWithOptions(application.WebviewWindowOptions{
				Title: "奇胜", URL: "about:blank", Width: 1200, Height: 800, Hidden: true,
			})
			hwnd = uintptr(window.NativeWindow())
			var hint sync.Once
			window.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
				if ctx.Err() != nil {
					return
				}
				event.Cancel()
				application.InvokeAsync(func() {
					if ctx.Err() == nil {
						window.Hide()
					}
				})
				if ctx.Err() == nil {
					hint.Do(func() {
						if err := windialog.Show("奇胜仍在后台运行。可通过系统托盘显示窗口或退出。", windows.MB_ICONINFORMATION); err != nil {
							options.logger.Warn("显示托盘提示失败", "error", err)
						}
					})
				}
			})
			menu := app.Menu.New()
			menu.Add("显示窗口").OnClick(func(*application.Context) { show() })
			menu.Add("退出").OnClick(func(*application.Context) {
				if ctx.Err() == nil {
					if err := options.stop(ctx); err != nil {
						showError(fmt.Errorf("退出奇胜: %w", err))
					}
				}
			})
			tray := app.SystemTray.New()
			tray.SetTooltip("奇胜")
			tray.SetMenu(menu).OnClick(show).OnRightClick(tray.ShowMenu)
		})
		if ctx.Err() == nil {
			// Windows 上 NewWithOptions 返回时 WebView2 已初始化，此时才签发短期令牌。
			target, err := options.loginURL(ctx)
			if err != nil {
				startupFailure <- err
				cancel()
			} else {
				application.InvokeSync(func() {
					if ctx.Err() == nil {
						window.SetURL(target)
						window.Show()
						close(options.ready)
					}
				})
			}
		}
		for {
			select {
			case <-ctx.Done():
				// Wails 异步处理 Close。先等窗口销毁，让 WebView2 释放后再退出消息循环。
				if window != nil {
					application.InvokeAsync(window.Close)
					select {
					case <-windowClosed:
					case <-done:
						return
					}
				}
				application.InvokeAsync(app.Quit)
				return
			case <-done:
				return
			case <-options.activate:
				show()
			case request := <-options.externalLinks:
				request.result <- request.dispatch(ctx, done, application.InvokeAsync, openExternalLink)
			case request := <-options.directories:
				application.InvokeAsync(func() {
					if ctx.Err() != nil || hwnd == 0 {
						request.result <- directoryResult{err: errDialogUnavailable}
						return
					}
					if request.ctx.Err() != nil {
						return
					}
					if pickingDirectory {
						request.result <- directoryResult{err: errDialogBusy}
						return
					}
					pickingDirectory = true
					defer func() { pickingDirectory = false }()
					path, err := pickDirectory(app, window)
					request.result <- directoryResult{path: path, err: err}
				})
			}
		}
	})
	err := app.Run()
	select {
	case startupErr := <-startupFailure:
		return errors.Join(startupErr, err)
	default:
		return err
	}
}
