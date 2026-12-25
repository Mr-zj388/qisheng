//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"golang.org/x/sys/windows"
)

func TestConsoleDataDirectoryPrecedence(t *testing.T) {
	for _, source := range []string{"环境变量", "默认目录"} {
		t.Run(source, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			base := testpath.TempDir(t)
			appData := filepath.Join(base, "local")
			dataDir := filepath.Join(appData, "Qisheng")
			envDir := ""
			if source == "环境变量" {
				envDir = filepath.Join(base, "env")
				dataDir = envDir
			}
			cmd, stop := consoleCommand(ctx, t, *consolePath, "serve", "--profile", "headless")
			cmd.Env = append(cmd.Environ(), "LOCALAPPDATA="+appData, "QISHENG_DATA_DIR="+envDir)
			process := launchConsole(t, cmd, stop)
			client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
			defer client.CloseIdleConnections()
			if _, err := waitForConsoleReady(t, ctx, process, client); err != nil {
				t.Fatal(err)
			}
			info, err := datadir.ReadInstance(dataDir)
			if err != nil || info.PID != uint32(cmd.Process.Pid) {
				t.Fatalf("实例应使用 %q，记录为 %+v，错误 %v", dataDir, info, err)
			}
		})
	}
}

func TestConsoleInstanceLockAndCrashRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dataDir := testpath.TempDir(t)
	first, process, url := startDataConsole(t, ctx, dataDir)
	info, err := datadir.ReadInstance(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.PID != uint32(first.Process.Pid) || info.Profile != "headless" || info.Version != *consoleVersion ||
		info.StartedAt.IsZero() || info.ProcessStartedAt.IsZero() || info.StartedAt.Before(info.ProcessStartedAt) ||
		!strings.HasSuffix(url, ":"+strconv.Itoa(info.HTTPPort)) {
		t.Fatalf("实例记录与正在运行的进程不符：%+v，HTTP 地址 %s", info, url)
	}
	// 普通文件读者也能读取记录，Windows 的排他字节锁不应覆盖内容。
	record, err := os.ReadFile(filepath.Join(dataDir, "run", "kernel.lock"))
	if err != nil || !strings.Contains(string(record), `"pid":`+strconv.Itoa(first.Process.Pid)) {
		t.Fatalf("运行期间无法读取实例记录：%s，错误 %v", record, err)
	}
	assertServeRejected(t, ctx, dataDir, fmt.Sprintf("PID %d", first.Process.Pid), `正在运行的组合为 "headless"`)

	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-process.exited
	if process.waitErr == nil {
		t.Fatal("强制结束的进程应以非零状态退出")
	}
	if _, err := datadir.ReadInstance(dataDir); err == nil {
		t.Fatal("已结束的进程仍被当作运行中的实例")
	}
	socket := filepath.Join(dataDir, "run", "qisheng.sock")
	if _, err := os.Lstat(socket); err != nil {
		t.Fatalf("强制结束后应留下用于验证恢复的套接字：%v", err)
	}
	second, _, _ := startDataConsole(t, ctx, dataDir)
	info, err = datadir.ReadInstance(dataDir)
	if err != nil || info.PID != uint32(second.Process.Pid) {
		t.Fatalf("重启后应取得实例锁并绑定原套接字地址：%+v，错误 %v", info, err)
	}
}

func TestConsoleRunDirectoryACL(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dataDir := testpath.TempDir(t)
	cmd, process, _ := startDataConsole(t, ctx, dataDir)
	runDir := filepath.Join(dataDir, "run")
	sd, err := windows.GetNamedSecurityInfo(runDir, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner, _, ownerErr := sd.Owner()
	control, _, controlErr := sd.Control()
	dacl, _, daclErr := sd.DACL()
	if err := errors.Join(ownerErr, controlErr, daclErr); err != nil {
		t.Fatal(err)
	}
	if owner == nil || !owner.Equals(user.User.Sid) || control&windows.SE_DACL_PROTECTED == 0 || dacl == nil || dacl.AceCount != 1 {
		t.Fatalf("运行目录应由当前用户拥有且只有一条受保护的权限项：%s", sd)
	}
	var ace *windows.ACCESS_ALLOWED_ACE
	if err := windows.GetAce(dacl, 0, &ace); err != nil {
		t.Fatal(err)
	}
	if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE ||
		!(*windows.SID)(unsafe.Pointer(&ace.SidStart)).Equals(user.User.Sid) {
		t.Fatalf("运行目录的授权对象应为当前用户：%s", sd)
	}
	if err := interruptConsole(ctx, cmd.Process); err != nil {
		t.Fatal(err)
	}
	<-process.exited
	if process.waitErr != nil {
		t.Fatal(process.waitErr)
	}
	otherACL, err := windows.SecurityDescriptorFromString(fmt.Sprintf("D:P(A;OICI;FA;;;%s)(A;OICI;FR;;;BU)", user.User.Sid))
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err = otherACL.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(runDir, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
	assertServeRejected(t, ctx, dataDir, "运行目录", "ACL")
	conn, err := datadir.DialContext(ctx, dataDir)
	if err == nil {
		_ = conn.Close()
		t.Fatal("客户端接受了其他用户可读的运行目录")
	}
	if !strings.Contains(err.Error(), "ACL") {
		t.Fatalf("客户端应说明目录的 ACL 无效：%v", err)
	}
}

func TestConsoleRejectsOverlongSocketPath(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := filepath.Join(testpath.TempDir(t), strings.Repeat("数", 32))
	assertServeRejected(t, ctx, dir, "本机套接字路径 "+filepath.Join(dir, "run", "qisheng.sock"), "AF_UNIX", "108", "更短的数据目录")
}

const (
	socketClientDataDir = "QISHENG_E2E_SOCKET_CLIENT_DATA_DIR"
	socketClientTCPURL  = "QISHENG_E2E_SOCKET_CLIENT_TCP_URL"
)

func TestConsoleLocalSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	elevated := windows.GetCurrentProcessToken().IsElevated()
	if dataDir := os.Getenv(socketClientDataDir); dataDir != "" {
		if elevated {
			t.Fatal("套接字客户端测试需要普通权限")
		}
		assertLocalSocketHTTP(t, ctx, dataDir, os.Getenv(socketClientTCPURL))
		return
	}
	t.Run("同权限链路", func(t *testing.T) {
		dataDir := testpath.TempDir(t)
		_, _, url := startDataConsoleBinary(t, ctx, dataDir, *probePath)
		assertLocalSocketHTTP(t, ctx, dataDir, url)
	})
	if !elevated {
		return
	}

	t.Run("普通权限链路", func(t *testing.T) {
		token := ordinaryTestToken(t)
		defer func() { _ = token.Close() }()
		dataDir := testpath.TempDir(t)
		cmd, stop := consoleCommand(ctx, t, *probePath, "serve", "--profile", "headless", "--data-dir", dataDir)
		// 套接字测试靠进程取消收尾，无需在受限令牌下新建独立控制台。
		cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.CREATE_NO_WINDOW}
		process := launchConsole(t, cmd, stop)
		tcp := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
		defer tcp.CloseIdleConnections()
		url, err := waitForConsoleReady(t, ctx, process, tcp)
		if err != nil {
			skipRestrictedProcessInitFailure(t, err, readConsoleLog(t, process.logPath))
			t.Fatal(err)
		}
		assertServeRejected(t, ctx, dataDir, fmt.Sprintf("PID %d", cmd.Process.Pid), "以管理员身份启动", "以普通权限运行")
		conn, err := datadir.DialContext(ctx, dataDir)
		if err == nil {
			_ = conn.Close()
			t.Fatal("提权客户端连接了普通权限实例")
		}
		if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), "已有实例以普通权限运行，请以普通权限重新运行") {
			t.Fatalf("提权客户端应收到普通权限提示：%v", err)
		}
		assertElevatedSocketRejected(t, ctx, dataDir)

		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := exec.CommandContext(ctx, exe, "-test.run=^TestConsoleLocalSocket$",
			"-qisheng-bin="+*consolePath, "-qisheng-e2e-bin="+*probePath, "-qisheng-version="+*consoleVersion)
		child.Env = append(child.Environ(), socketClientDataDir+"="+dataDir, socketClientTCPURL+"="+url)
		child.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CreationFlags: windows.CREATE_NO_WINDOW}
		if output, err := child.CombinedOutput(); err != nil {
			skipRestrictedProcessInitFailure(t, err, string(output))
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				t.Fatalf("普通权限套接字客户端退出，退出码 0x%08X，输出 %q", uint32(exit.ExitCode()), output)
			}
			t.Fatalf("启动普通权限套接字客户端失败：%v，输出 %q", err, output)
		}
	})
}

func assertLocalSocketHTTP(t *testing.T, ctx context.Context, dataDir, url string) {
	t.Helper()
	tcp := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer tcp.CloseIdleConnections()
	status, body, err := request(ctx, tcp, http.MethodGet, url+"/healthz")
	if err != nil {
		t.Fatal(err)
	}

	local := &http.Client{Timeout: time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return datadir.DialContext(ctx, dataDir)
		},
	}}
	defer local.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://qisheng/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := local.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	content, readErr := io.ReadAll(res.Body)
	if err := errors.Join(readErr, res.Body.Close()); err != nil || res.StatusCode != status || string(content) != string(body) {
		t.Fatalf("套接字与 TCP 的健康检查不一致：HTTP %d %q，TCP %d %q，错误 %v", res.StatusCode, content, status, body, err)
	}
	if res.Header.Get("Cross-Origin-Resource-Policy") != "same-origin" || res.Header.Get("X-Content-Type-Options") != "nosniff" ||
		res.Header.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("套接字响应缺少安全响应头：%v", res.Header)
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodPost, "http://qisheng/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "https://example.test")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	res, err = local.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Body.Close(); err != nil || res.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("套接字请求应到达路由的方法检查：HTTP %d，错误 %v", res.StatusCode, err)
	}

	assertLocalSocketLogin(t, ctx, dataDir, url, local, tcp)
	assertConsoleStatus(t, ctx, dataDir, url)
	for _, action := range []struct {
		name   string
		status int
	}{
		{"preview-disable", http.StatusOK},
		{"disable", http.StatusOK},
		{"enable", http.StatusOK},
		{"retry", http.StatusConflict},
	} {
		code, body, err := request(ctx, local, http.MethodPost, "http://qisheng/api/system/plugins/conversations/"+action.name)
		if err != nil || code != action.status || (action.name == "retry" && !strings.Contains(string(body), "PLUGIN_NOT_FAILED")) {
			t.Fatalf("套接字上的 %s 应可调用，实际 HTTP %d，响应 %s，错误 %v", action.name, code, body, err)
		}
	}
}

func assertConsoleStatus(t *testing.T, ctx context.Context, dataDir, origin string) {
	t.Helper()
	address, err := url.Parse(origin)
	if err != nil {
		t.Fatal(err)
	}
	want := "组合：headless\n版本：" + *consoleVersion + "\nHTTP 端口：" + address.Port() + "\n插件：\n"
	plugins := []string{"server", "storage", "auth", "secrets", "shell", "system", "egress", "models", "llmapi", "tools", "web", "exa", "mcp", "agents", "projects", "conversations"}
	for _, id := range plugins {
		want += "  " + id + "\t运行中\t进程内\n"
	}

	// /readyz 只保证关键插件运行，非关键插件的状态以命令输出为准。
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		output, err := exec.CommandContext(ctx, *consolePath, "status", "--data-dir", dataDir).CombinedOutput()
		if err != nil {
			t.Fatalf("qisheng status 失败：%v，%s", err, output)
		}
		got := string(output)
		if strings.Count(got, "\t运行中\t") == len(plugins) {
			if got != want {
				t.Fatalf("qisheng status 应返回当前实例的元数据和插件状态，得到：\n%s\n期望：\n%s", got, want)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("等待非关键插件进入运行中失败：%v，qisheng status 最后输出：\n%s", ctx.Err(), got)
		case <-ticker.C:
		}
	}
}

func assertLocalSocketLogin(t *testing.T, ctx context.Context, dataDir, origin string, local, tcp *http.Client) {
	t.Helper()
	const requesterPath = "/api/server/requester-probe"
	assertRequester := func(client *http.Client, address, want string) {
		t.Helper()
		code, data, err := request(ctx, client, http.MethodGet, address+requesterPath)
		var response struct {
			Data struct{ Kind, Client string }
		}
		if err != nil || code != http.StatusOK || json.Unmarshal(data, &response) != nil ||
			response.Data.Kind != "REQUESTER_KIND_USER" || response.Data.Client != want {
			t.Fatalf("请求者应为用户和 %s，实际 HTTP %d %s (%v)", want, code, data, err)
		}
	}
	assertRequester(local, "http://qisheng", "CLIENT_KIND_CLI")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://qisheng"+requesterPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer unsupported")
	response, err := local.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("带访问令牌的套接字请求不能视为用户本人，返回 HTTP %d (%v)", response.StatusCode, err)
	}

	cmd := exec.CommandContext(ctx, *probePath, "open", "--data-dir", dataDir)
	cmd.Env = append(cmd.Environ(), "QISHENG_E2E_CAPTURE_BROWSER_URL=1")
	output, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("open 子进程失败：%v，%s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	target, err := url.Parse(strings.TrimSpace(string(output)))
	if err != nil || target.Scheme+"://"+target.Host != origin || target.Path != "/" || target.RawQuery != "" {
		t.Fatal("open 应交给浏览器同一实例的首页地址")
	}
	values, err := url.ParseQuery(target.Fragment)
	if err != nil || values.Get("login") == "" || len(values) != 1 {
		t.Fatal("open 应在 URL 片段中传递登录令牌")
	}
	exchangeLoginToken(t, ctx, tcp, origin, values.Get("login"))
	assertRequester(tcp, origin, "CLIENT_KIND_BROWSER")
}

func assertElevatedSocketRejected(t *testing.T, ctx context.Context, dataDir string) {
	t.Helper()
	// 绕过客户端的实例记录检查，验证普通权限的监听端主动拒绝提权连接。
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(dataDir, "run", "qisheng.sock"))
	if err != nil {
		t.Fatalf("发起原始套接字连接失败：%v", err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// 监听端可能在请求写入前关闭连接，读取也必须无法得到 HTTP 响应。
	_, _ = io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: qisheng\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("套接字向提权进程返回了 HTTP %d", resp.StatusCode)
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		t.Fatalf("监听端未及时关闭提权连接：%v", err)
	}
}

func skipRestrictedProcessInitFailure(t *testing.T, err error, output string) {
	t.Helper()
	var exit *exec.ExitError
	if output == "" && errors.As(err, &exit) && uint32(exit.ExitCode()) == uint32(windows.STATUS_DLL_INIT_FAILED) {
		t.Skipf("受限令牌无法初始化子进程：%v", err)
	}
}

func ordinaryTestToken(t *testing.T) windows.Token {
	t.Helper()
	var token, ordinary windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_DUPLICATE|windows.TOKEN_ASSIGN_PRIMARY, &token); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = token.Close() }()
	// LUA_TOKEN 去除管理员能力，适用于 CI 关闭 UAC、没有关联普通令牌的情况。
	const luaToken = 4
	create := windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")
	result, _, callErr := create.Call(uintptr(token), luaToken, 0, 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&ordinary)))
	if result == 0 {
		t.Fatalf("创建普通权限测试令牌：%v", callErr)
	}
	if ordinary.IsElevated() {
		_ = ordinary.Close()
		t.Fatal("测试令牌仍处于提权状态")
	}
	return ordinary
}

func startDataConsole(t *testing.T, ctx context.Context, dataDir string) (*exec.Cmd, *consoleProcess, string) {
	t.Helper()
	return startDataConsoleBinary(t, ctx, dataDir, *consolePath)
}

func startDataConsoleBinary(t *testing.T, ctx context.Context, dataDir, binary string) (*exec.Cmd, *consoleProcess, string) {
	t.Helper()
	cmd, stop := consoleCommand(ctx, t, binary, "serve", "--profile", "headless", "--data-dir", dataDir)
	process := launchConsole(t, cmd, stop)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	url, err := waitForConsoleReady(t, ctx, process, client)
	if err != nil {
		t.Fatal(err)
	}
	return cmd, process, url
}

func assertServeRejected(t *testing.T, ctx context.Context, dataDir string, fragments ...string) {
	t.Helper()
	cmd := exec.CommandContext(ctx, *consolePath, "serve", "--profile", "headless", "--data-dir", dataDir)
	_, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("控制台应拒绝启动并以状态码 1 退出，实际为 %v", err)
	}
	for _, fragment := range fragments {
		if !strings.Contains(string(exit.Stderr), fragment) {
			t.Errorf("标准错误缺少 %q：%s", fragment, exit.Stderr)
		}
	}
}
