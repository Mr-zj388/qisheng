//go:build e2e

package e2e

import (
	"context"
	"debug/pe"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"github.com/Mr-zj388/qisheng/sdk/proctree"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/w32"
	"golang.org/x/sys/windows"
)

var (
	desktopPath  = flag.String("qishengw-bin", "../bin/qishengw.exe", "桌面版路径")
	desktopProbe = flag.String("qishengw-e2e-bin", "../bin/qishengw-e2e.exe", "带无窗口探针的桌面版路径")
)

func TestWindowsExecutableSubsystems(t *testing.T) {
	for _, tc := range []struct {
		path string
		want uint16
	}{
		{*consolePath, pe.IMAGE_SUBSYSTEM_WINDOWS_CUI},
		{*desktopPath, pe.IMAGE_SUBSYSTEM_WINDOWS_GUI},
	} {
		t.Run(filepath.Base(tc.path), func(t *testing.T) {
			file, err := pe.Open(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = file.Close() }()
			var got uint16
			switch header := file.OptionalHeader.(type) {
			case *pe.OptionalHeader32:
				got = header.Subsystem
			case *pe.OptionalHeader64:
				got = header.Subsystem
			default:
				t.Fatalf("PE 缺少可选头：%T", header)
			}
			if got != tc.want {
				t.Fatalf("PE 子系统为 %d，应为 %d", got, tc.want)
			}
		})
	}
}

func TestDesktopStartupWithoutWebView2(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dataDir := testpath.TempDir(t)
	stopFile := filepath.Join(dataDir, "stop")
	if err := os.WriteFile(stopFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, *desktopProbe, "--data-dir", dataDir)
	cmd.Env = append(cmd.Environ(), "QISHENG_E2E_WEBVIEW2_MISSING=1", "QISHENG_E2E_DESKTOP_STOP_FILE="+stopFile)
	output, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("缺少 WebView2 时桌面版应以状态码 1 退出：%v，输出 %q", err, output)
	}
	for _, fragment := range []string{
		"关键插件 desktop 启动失败", "未找到 WebView2 Runtime", "下载并安装 WebView2 Evergreen Runtime",
		"https://developer.microsoft.com/en-us/microsoft-edge/webview2/",
	} {
		if !strings.Contains(string(output), fragment) {
			t.Errorf("桌面错误提示缺少 %q：%s", fragment, output)
		}
	}
	log := readDesktopLog(t, dataDir)
	if strings.Contains(log, `"msg":"插件已启动","plugin_id":"desktop"`) {
		t.Error("缺少 WebView2 时桌面插件不应进入运行状态")
	}
	for _, match := range regexp.MustCompile(`"msg":"插件已启动","plugin_id":"([^"]+)"`).FindAllStringSubmatch(log, -1) {
		if !strings.Contains(log, `"msg":"插件已停止","plugin_id":"`+match[1]+`"`) {
			t.Errorf("已启动的插件 %s 未完成关停：%s", match[1], log)
		}
	}
	for _, edge := range [][2]string{
		{"desktop", "server"}, {"desktop", "shell"}, {"server", "auth"},
		{"auth", "storage"}, {"shell", "storage"}, {"storage", "kernel"},
		{"secrets", "storage"}, {"system", "kernel"}, {"egress", "secrets"}, {"egress", "storage"},
	} {
		first := strings.Index(log, `"msg":"插件已停止","plugin_id":"`+edge[0]+`"`)
		second := strings.Index(log, `"msg":"插件已停止","plugin_id":"`+edge[1]+`"`)
		if first < 0 && (edge[0] == "secrets" || edge[0] == "system" || edge[0] == "egress") {
			continue // 非关键插件与 desktop 独立启动，失败时可能尚未开始。
		}
		if first < 0 || second <= first {
			t.Errorf("应先停止 %s，再停止 %s：%s", edge[0], edge[1], log)
		}
	}
	record, err := os.ReadFile(filepath.Join(dataDir, "run", "kernel.lock"))
	if err != nil || len(record) != 0 {
		t.Errorf("实例记录应在退出前清空：%q，错误 %v", record, err)
	}
}

func TestDesktopCloseToTray(t *testing.T) {
	if windows.GetShellWindow() == 0 {
		t.Skip("托盘交互需要 Windows 桌面")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	dataDir := testpath.TempDir(t)
	// 用独立 Job Object 托管桌面进程树：WebView2 浏览器子进程在宿主退出后
	// 仍会在后台异步刷盘并锁住 EBWebView 目录，测试收尾或异常退出时需整树回收。
	logFile, err := os.Create(filepath.Join(t.TempDir(), "console.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logFile.Close(); err != nil {
			t.Error(err)
		}
		if t.Failed() {
			t.Log(readConsoleLog(t, logFile.Name()))
		}
	})
	cmd := exec.Command(*desktopPath, "--data-dir", dataDir)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	stopTree, err := proctree.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	stopOnCancel := context.AfterFunc(ctx, func() { _ = stopTree() })
	process := &consoleProcess{exited: make(chan struct{}), logPath: logFile.Name()}
	go func() {
		process.waitErr = cmd.Wait()
		close(process.exited)
	}()
	treeStopped := false
	t.Cleanup(func() {
		stopOnCancel()
		if !treeStopped {
			if err := stopTree(); err != nil {
				t.Errorf("回收桌面进程树失败：%v", err)
			}
		}
		<-process.exited
	})

	// 只操作本次启动的桌面实例。Wails 通过仅接收消息的窗口处理托盘菜单。
	findWindow := windows.NewLazySystemDLL("user32.dll").NewProc("FindWindowExW")
	find := func(parent w32.HWND, class string) w32.HWND {
		var handle uintptr
		for {
			handle, _, _ = findWindow.Call(uintptr(parent), handle, 0, 0)
			if handle == 0 {
				return 0
			}
			hwnd := w32.HWND(handle)
			if _, pid := w32.GetWindowThreadProcessId(hwnd); pid == cmd.Process.Pid && w32.GetClassName(hwnd) == class &&
				(parent == w32.HWND_MESSAGE || w32.IsWindowVisible(hwnd)) {
				return hwnd
			}
		}
	}
	waitVisible := func(visible bool) w32.HWND {
		t.Helper()
		for {
			if dialog := find(0, "#32770"); dialog != 0 {
				// 记录失败后关闭对话框，让测试实例仍能经托盘正常退出并释放 WebView2。
				t.Error("桌面窗口不应弹出模态提示框")
				w32.PostMessage(dialog, w32.WM_CLOSE, 0, 0)
			}
			if window := find(0, "WailsWebviewWindow"); (window != 0) == visible {
				return window
			}
			select {
			case <-process.exited:
				t.Fatalf("桌面进程提前退出：%v", process.waitErr)
			case <-ctx.Done():
				t.Fatalf("等待窗口可见性变为 %t 超时", visible)
			case <-time.After(25 * time.Millisecond):
			}
		}
	}
	window := waitVisible(true)
	tray := find(w32.HWND_MESSAGE, "WailsWebviewWindow")
	if tray == 0 {
		t.Fatal("未找到托盘消息窗口")
	}
	// Wails 的托盘菜单命令从 MenuItemMsgID + 1 开始，依次为“显示窗口”和“退出”。
	w32.PostMessage(window, w32.WM_CLOSE, 0, 0)
	waitVisible(false)
	// 隐藏和弹窗可能发生在不同线程。首次隐藏后再次检查，避免漏掉稍后才显示的模态框。
	time.Sleep(time.Second)
	waitVisible(false)
	w32.PostMessage(tray, w32.WM_COMMAND, application.MenuItemMsgID+1, 0)
	if waitVisible(true) != window {
		t.Fatal("托盘应重新显示原窗口")
	}
	w32.PostMessage(window, w32.WM_CLOSE, 0, 0)
	waitVisible(false)
	w32.PostMessage(tray, w32.WM_COMMAND, application.MenuItemMsgID+2, 0)
	select {
	case <-process.exited:
		if process.waitErr != nil {
			t.Fatalf("从托盘退出失败：%v", process.waitErr)
		}
	case <-ctx.Done():
		t.Fatal("托盘退出后桌面进程未结束")
	}

	// 主进程已正常退出。立即经 Job Object 回收仍在本测试数据目录刷盘的
	// WebView2 后代进程，只影响本次测试进程树，不触及宿主机其他进程。
	stopOnCancel()
	treeStopped = true
	if err := stopTree(); err != nil {
		t.Fatalf("回收 WebView2 子进程树失败：%v", err)
	}

	// 进程树清空后，内核或安全软件仍可能短暂持锁，在原有时限内重试删除。
	for {
		err := os.RemoveAll(filepath.Join(dataDir, "webview2"))
		if err == nil {
			return
		}
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) && !errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("等待 WebView2 释放测试目录超时：%v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func TestDesktopActivationAndShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	dataDir := testpath.TempDir(t)
	elevated := windows.GetCurrentProcessToken().IsElevated()
	configure := func(cmd *exec.Cmd) {
		// 全部子进程默认继承测试进程的提权状态。
		cmd.Env = append(cmd.Environ(), "QISHENG_DATA_DIR="+dataDir, "QISHENG_PROFILE=headless")
		cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	}
	first, stop := consoleCommand(ctx, t, *desktopProbe)
	configure(first)
	stopFile := filepath.Join(dataDir, "request-desktop-stop")
	first.Env = append(first.Env, "QISHENG_E2E_DESKTOP_STOP_FILE="+stopFile)
	process := launchConsole(t, first, stop)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()

	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	var origin string
	for {
		info, err := datadir.ReadInstance(dataDir)
		if err == nil && info.HTTPPort != 0 {
			if info.Profile != "desktop" || info.PID != uint32(first.Process.Pid) || info.Elevated != elevated {
				t.Fatalf("桌面版默认组合、实例 PID 或提权状态不符：%+v", info)
			}
			origin = fmt.Sprintf("http://127.0.0.1:%d", info.HTTPPort)
			status, _, err := request(ctx, client, http.MethodGet, origin+"/readyz")
			if err == nil && status == http.StatusOK {
				log := readDesktopLog(t, dataDir)
				if strings.Contains(log, `"msg":"插件已启动","plugin_id":"secrets"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"system"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"egress"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"llmapi"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"tools"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"web"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"exa"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"mcp"`) &&
					strings.Contains(log, `"msg":"插件已启动","plugin_id":"conversations"`) {
					break
				}
			}
		}
		select {
		case <-process.exited:
			t.Fatalf("桌面版在就绪前退出：%v，输出 %q", process.waitErr, readConsoleLog(t, process.logPath))
		case <-ctx.Done():
			t.Fatalf("等待桌面版就绪超时：%s", readDesktopLog(t, dataDir))
		case <-ticker.C:
		}
	}

	statusCmd := exec.CommandContext(ctx, *consolePath, "status")
	configure(statusCmd)
	output, err := statusCmd.CombinedOutput()
	if err != nil || !strings.Contains(string(output), "组合：desktop\n") ||
		!strings.Contains(string(output), "\n  system\t运行中\t进程内\n") ||
		!strings.Contains(string(output), "\n  egress\t运行中\t进程内\n") ||
		!strings.Contains(string(output), "\n  llmapi\t运行中\t进程内\n") ||
		!strings.Contains(string(output), "\n  tools\t运行中\t进程内\n") ||
		!strings.Contains(string(output), "\n  mcp\t运行中\t进程内\n") ||
		!strings.Contains(string(output), "\n  conversations\t运行中\t进程内\n") ||
		!strings.Contains(string(output), "\n  desktop\t运行中\t进程内\n") {
		t.Fatalf("status 应通过本机套接字报告桌面组合及已启动的插件：%v，输出 %q", err, output)
	}
	if elevated {
		t.Run("普通权限子进程不能驱动管理员实例", func(t *testing.T) {
			token := ordinaryTestToken(t)
			defer func() { _ = token.Close() }()
			for _, cmd := range []*exec.Cmd{
				exec.CommandContext(ctx, *consolePath, "status"),
				exec.CommandContext(ctx, *desktopProbe),
			} {
				configure(cmd)
				cmd.SysProcAttr.Token = syscall.Token(token)
				output, err := cmd.CombinedOutput()
				skipRestrictedProcessInitFailure(t, err, string(output))
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
					!strings.Contains(string(output), "已有实例以管理员身份运行，请以管理员身份重新运行") ||
					strings.Contains(string(output), "请先运行 qisheng serve") {
					t.Errorf("%s 应拒绝跨权限操作并说明如何重试：%v，输出 %q", cmd.Args, err, output)
				}
			}
		})
	}

	// 即使持有有效登录会话，TCP 客户端也不能激活桌面窗口。
	loginWithProbe(t, ctx, client, origin)
	if status, body, err := request(ctx, client, http.MethodPost, origin+"/api/desktop/activate"); err != nil ||
		status != http.StatusUnauthorized || !strings.Contains(string(body), "UNAUTHORIZED") {
		t.Fatalf("TCP 激活应被拒绝，实际返回 HTTP %d：%s，错误 %v", status, body, err)
	}
	t.Run("外链只允许桌面客户端打开 HTTP 与 HTTPS", func(t *testing.T) {
		browser := client
		desktop := &http.Client{Transport: browser.Transport, Timeout: browser.Timeout}
		loginClientWithProbe(t, ctx, desktop, origin, "desktop")
		assertThemeResponse(t, ctx, desktop, origin, themeExchange{
			method: http.MethodGet, status: http.StatusOK,
			data: `{"preference":"system","client":"CLIENT_KIND_DESKTOP"}`,
		})
		for _, tc := range []struct {
			client *http.Client
			method string
			body   string
			status int
			code   string
		}{
			{browser, http.MethodPost, `{"url":"https://example.com/denied"}`, http.StatusForbidden, "DESKTOP_CLIENT_REQUIRED"},
			{desktop, http.MethodGet, "", http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED"},
			{desktop, http.MethodPost, `{"url":"file:///C:/example"}`, http.StatusUnprocessableEntity, "INVALID_EXTERNAL_URL"},
			{desktop, http.MethodPost, `{"url":"//example.com/invalid"}`, http.StatusUnprocessableEntity, "INVALID_EXTERNAL_URL"},
			{desktop, http.MethodPost, `{"url":"https://example.com/allowed"}`, http.StatusOK, ""},
		} {
			req, err := http.NewRequestWithContext(ctx, tc.method, origin+"/api/desktop/open-external", strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			res, err := tc.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if err != nil || res.StatusCode != tc.status || !strings.Contains(string(body), tc.code) {
				t.Fatalf("外链接口返回 HTTP %d：%s，错误 %v，应为 %d %s", res.StatusCode, body, err, tc.status, tc.code)
			}
		}
		log := readDesktopLog(t, dataDir)
		if strings.Count(log, "桌面测试窗口已收到外链请求") != 1 ||
			!strings.Contains(log, "https://example.com/allowed") {
			t.Fatalf("只有许可的桌面请求应到达窗口：%s", log)
		}
	})
	second := exec.CommandContext(ctx, *desktopProbe)
	configure(second)
	if output, err := second.CombinedOutput(); err != nil {
		t.Fatalf("第二个桌面进程应成功请求激活并退出：%v，输出 %q", err, output)
	}
	const activationMessage = `"msg":"桌面测试窗口已收到激活请求"`
	for !strings.Contains(readDesktopLog(t, dataDir), activationMessage) {
		select {
		case <-process.exited:
			t.Fatalf("首个进程在收到独立关停信号前退出：%v", process.waitErr)
		case <-ctx.Done():
			t.Fatal("首个进程未收到激活请求")
		case <-ticker.C:
		}
	}
	if status, _, err := request(ctx, client, http.MethodGet, origin+"/readyz"); err != nil || status != http.StatusOK {
		t.Fatalf("激活请求结束后首个进程应仍然就绪，实际返回 HTTP %d，错误 %v", status, err)
	}
	if err := os.WriteFile(stopFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-process.exited:
		if process.waitErr != nil {
			t.Fatalf("StopKernel 应使已有桌面进程以状态码 0 退出：%v", process.waitErr)
		}
	case <-ctx.Done():
		t.Fatal("已有桌面进程收到独立关停信号后未完成关停")
	}

	log := readDesktopLog(t, dataDir)
	activation := strings.Index(log, activationMessage)
	stops := regexp.MustCompile(`"msg":"插件已停止","plugin_id":"([^"]+)"`).FindAllStringSubmatchIndex(log, -1)
	order := make(map[string]int, len(stops))
	for _, match := range stops {
		order[log[match[2]:match[3]]] = match[0]
	}
	if activation < 0 || len(stops) != 18 || len(order) != 18 {
		t.Fatalf("已有桌面进程应收到激活请求并停止全部十七个插件和内核服务：%s", log)
	}
	for _, edge := range [][2]string{
		{"desktop", "server"}, {"desktop", "shell"}, {"desktop", "auth"},
		{"server", "auth"}, {"auth", "storage"}, {"shell", "storage"}, {"secrets", "storage"},
		{"storage", "kernel"}, {"system", "kernel"}, {"egress", "secrets"}, {"egress", "storage"},
		{"conversations", "agents"}, {"conversations", "storage"}, {"agents", "models"}, {"agents", "storage"},
		{"conversations", "projects"}, {"conversations", "desktop"}, {"projects", "storage"}, {"tools", "storage"},
		{"models", "secrets"}, {"models", "storage"}, {"llmapi", "egress"},
		{"web", "egress"}, {"exa", "egress"}, {"exa", "secrets"},
		{"mcp", "storage"}, {"mcp", "secrets"}, {"mcp", "egress"},
	} {
		if order[edge[0]] <= activation || order[edge[1]] <= order[edge[0]] {
			t.Errorf("应在收到激活后先停止 %s，再停止 %s：%s", edge[0], edge[1], log)
		}
	}
}

func readDesktopLog(t *testing.T, dir string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "logs", "qisheng-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		log.Write(data)
	}
	return log.String()
}
