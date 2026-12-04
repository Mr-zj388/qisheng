package egress

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winHTTPAccessTypeNoProxy   = 1
	winHTTPAutoProxyAutoDetect = 1
	winHTTPAutoProxyConfigURL  = 2
	winHTTPAutoDetectDHCP      = 1
	winHTTPAutoDetectDNSA      = 2
	winHTTPFlagAsync           = 0x10000000
	winHTTPStatusRequestError  = 0x00200000
	winHTTPStatusProxyComplete = 0x01000000
	winHTTPSchemeHTTP          = 1
	winHTTPSchemeHTTPS         = 2
)

var (
	winHTTP                = windows.NewLazySystemDLL("winhttp.dll")
	winHTTPOpen            = winHTTP.NewProc("WinHttpOpen")
	winHTTPCloseHandle     = winHTTP.NewProc("WinHttpCloseHandle")
	winHTTPGetIEConfig     = winHTTP.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	winHTTPSetCallback     = winHTTP.NewProc("WinHttpSetStatusCallback")
	winHTTPCreateResolver  = winHTTP.NewProc("WinHttpCreateProxyResolver")
	winHTTPGetProxy        = winHTTP.NewProc("WinHttpGetProxyForUrlEx")
	winHTTPGetProxyResult  = winHTTP.NewProc("WinHttpGetProxyResult")
	winHTTPFreeProxyResult = winHTTP.NewProc("WinHttpFreeProxyResult")
	globalFree             = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
	winHTTPProxyCallback   = windows.NewCallback(onWinHTTPProxyStatus)
)

// 用整数关联回调，避免把 Go 指针交给 WinHTTP，也可丢弃已取消请求的迟到回调。
var winHTTPProxyCalls = struct {
	sync.Mutex
	next    uintptr
	waiters map[uintptr]chan windows.Errno
}{waiters: make(map[uintptr]chan windows.Errno)}

// 保留 winhttp.h 的字段顺序。Windows BOOL 为 32 位，指针按平台对齐。
type winHTTPCurrentUserIEProxyConfig struct {
	autoDetect uint32
	pacURL     *uint16
	proxy      *uint16
	bypass     *uint16
}

type winHTTPAutoProxyOptions struct {
	flags                 uint32
	autoDetectFlags       uint32
	pacURL                *uint16
	reservedPointer       uintptr
	reserved              uint32
	autoLogonIfChallenged uint32
}

type winHTTPAsyncResult struct {
	_         uintptr // dwResult，当前只读取错误码。
	errorCode uint32
}

type winHTTPProxyResult struct {
	count   uint32
	entries *winHTTPProxyResultEntry
}

type winHTTPProxyResultEntry struct {
	isProxy uint32
	_       uint32 // fBypass，直连路由只需检查 isProxy。
	scheme  int32
	host    *uint16
	port    uint16
}

func readSystemProxyConfig() (SystemProxyConfig, error) {
	var config winHTTPCurrentUserIEProxyConfig
	ok, _, err := winHTTPGetIEConfig.Call(uintptr(unsafe.Pointer(&config)))
	defer freeWinHTTPStrings(config.pacURL, config.proxy, config.bypass)
	if ok == 0 {
		if err == windows.ERROR_FILE_NOT_FOUND {
			// 与 Codex 一致，没有当前用户配置记录时仍尝试 WPAD。
			return SystemProxyConfig{AutoDetect: true}, nil
		}
		return SystemProxyConfig{}, fmt.Errorf("读取 Windows 代理设置: %w", err)
	}
	return SystemProxyConfig{
		AutoDetect: config.autoDetect != 0,
		PACURL:     strings.TrimSpace(windows.UTF16PtrToString(config.pacURL)),
		Proxy:      strings.TrimSpace(windows.UTF16PtrToString(config.proxy)),
		Bypass:     windows.UTF16PtrToString(config.bypass),
	}, nil
}

func resolveAutomaticProxy(ctx context.Context, target *url.URL, pacURL string) (*url.URL, error) {
	options := winHTTPAutoProxyOptions{flags: winHTTPAutoProxyAutoDetect, autoDetectFlags: winHTTPAutoDetectDHCP | winHTTPAutoDetectDNSA}
	if pacURL != "" {
		pac, err := windows.UTF16PtrFromString(pacURL)
		if err != nil {
			return nil, fmt.Errorf("PAC 地址无效: %w", err)
		}
		options = winHTTPAutoProxyOptions{flags: winHTTPAutoProxyConfigURL, pacURL: pac, autoLogonIfChallenged: 1}
	}
	requestURL := *target
	requestURL.Fragment, requestURL.RawFragment = "", ""
	request, err := windows.UTF16PtrFromString(requestURL.String())
	if err != nil {
		return nil, fmt.Errorf("出网目标地址无效: %w", err)
	}
	defer runtime.KeepAlive(request)
	defer runtime.KeepAlive(&options)
	session, _, err := winHTTPOpen.Call(0, winHTTPAccessTypeNoProxy, 0, 0, winHTTPFlagAsync)
	if session == 0 {
		return nil, fmt.Errorf("打开 WinHTTP 会话: %w", err)
	}
	defer func() { _, _, _ = winHTTPCloseHandle.Call(session) }()

	previous, _, err := winHTTPSetCallback.Call(session, winHTTPProxyCallback, winHTTPStatusRequestError|winHTTPStatusProxyComplete, 0)
	if previous == ^uintptr(0) {
		return nil, fmt.Errorf("注册 WinHTTP 解析回调: %w", err)
	}
	var resolver uintptr
	code, _, _ := winHTTPCreateResolver.Call(session, uintptr(unsafe.Pointer(&resolver)))
	if code != 0 {
		return nil, fmt.Errorf("创建 WinHTTP 解析器: %w", windows.Errno(code))
	}
	// 关闭异步解析句柄会取消未完成的 PAC 下载或 WPAD 探测。
	defer func() { _, _, _ = winHTTPCloseHandle.Call(resolver) }()
	return awaitWinHTTPProxy(ctx, resolver, request, &options)
}

func awaitWinHTTPProxy(ctx context.Context, resolver uintptr, request *uint16, options *winHTTPAutoProxyOptions) (*url.URL, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	completed := make(chan windows.Errno, 1)
	winHTTPProxyCalls.Lock()
	winHTTPProxyCalls.next++
	id := winHTTPProxyCalls.next
	winHTTPProxyCalls.waiters[id] = completed
	winHTTPProxyCalls.Unlock()
	defer func() {
		winHTTPProxyCalls.Lock()
		delete(winHTTPProxyCalls.waiters, id)
		winHTTPProxyCalls.Unlock()
	}()

	code, _, _ := winHTTPGetProxy.Call(resolver, uintptr(unsafe.Pointer(request)), uintptr(unsafe.Pointer(options)), id)
	if code != uintptr(windows.ERROR_IO_PENDING) {
		return nil, fmt.Errorf("启动 WinHTTP 自动代理解析: %w", windows.Errno(code))
	}
	select {
	case status := <-completed:
		if status != 0 {
			return nil, fmt.Errorf("WinHTTP 自动代理解析失败: %w", status)
		}
		return readWinHTTPProxyResult(resolver)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func onWinHTTPProxyStatus(_ uintptr, id uintptr, status uint32, info *winHTTPAsyncResult, size uint32) uintptr {
	winHTTPProxyCalls.Lock()
	completed := winHTTPProxyCalls.waiters[id]
	winHTTPProxyCalls.Unlock()
	if completed == nil {
		return 0
	}
	var code windows.Errno
	switch status {
	case winHTTPStatusProxyComplete:
	case winHTTPStatusRequestError:
		code = windows.ERROR_INVALID_DATA
		if info != nil && uintptr(size) >= unsafe.Sizeof(*info) && info.errorCode != 0 {
			code = windows.Errno(info.errorCode)
		}
	default:
		return 0
	}
	select {
	case completed <- code:
	default:
	}
	return 0
}

func readWinHTTPProxyResult(resolver uintptr) (*url.URL, error) {
	var result winHTTPProxyResult
	code, _, _ := winHTTPGetProxyResult.Call(resolver, uintptr(unsafe.Pointer(&result)))
	if code != 0 {
		return nil, fmt.Errorf("读取 WinHTTP 自动代理结果: %w", windows.Errno(code))
	}
	defer func() { _, _, _ = winHTTPFreeProxyResult.Call(uintptr(unsafe.Pointer(&result))) }()
	if result.entries == nil {
		return nil, errUnusableWindowsProxy
	}
	for _, entry := range unsafe.Slice(result.entries, result.count) {
		if entry.isProxy == 0 {
			return nil, nil
		}
		var scheme string
		switch entry.scheme {
		case winHTTPSchemeHTTP:
			scheme = "http"
		case winHTTPSchemeHTTPS:
			scheme = "https"
		default:
			// 与原有解析相同，跳过 WinHTTP 列表里的 SOCKS 等指令。
			continue
		}
		host := windows.UTF16PtrToString(entry.host)
		if entry.port != 0 {
			host = net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(int(entry.port)))
		}
		if proxy, err := parseProxy(scheme+"://"+host, false); err == nil {
			return proxy, nil
		}
	}
	return nil, errUnusableWindowsProxy
}

func freeWinHTTPStrings(values ...*uint16) {
	for _, value := range values {
		if value != nil {
			_, _, _ = globalFree.Call(uintptr(unsafe.Pointer(value)))
		}
	}
}
