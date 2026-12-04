package egress

import (
	"fmt"
	"net/url"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winHTTPAccessTypeNoProxy    = 1
	winHTTPAccessTypeNamedProxy = 3
	winHTTPAutoProxyAutoDetect  = 1
	winHTTPAutoProxyConfigURL   = 2
	winHTTPAutoDetectDHCP       = 1
	winHTTPAutoDetectDNSA       = 2
)

var (
	winHTTP            = windows.NewLazySystemDLL("winhttp.dll")
	winHTTPOpen        = winHTTP.NewProc("WinHttpOpen")
	winHTTPCloseHandle = winHTTP.NewProc("WinHttpCloseHandle")
	winHTTPGetIEConfig = winHTTP.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	winHTTPGetProxy    = winHTTP.NewProc("WinHttpGetProxyForUrl")
	globalFree         = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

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

type winHTTPProxyInfo struct {
	accessType uint32
	proxy      *uint16
	bypass     *uint16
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

func resolveAutomaticProxy(target *url.URL, pacURL string) (*url.URL, error) {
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
	session, _, err := winHTTPOpen.Call(0, winHTTPAccessTypeNoProxy, 0, 0, 0)
	if session == 0 {
		return nil, fmt.Errorf("打开 WinHTTP 会话: %w", err)
	}
	defer func() { _, _, _ = winHTTPCloseHandle.Call(session) }()

	var info winHTTPProxyInfo
	ok, _, err := winHTTPGetProxy.Call(session, uintptr(unsafe.Pointer(request)), uintptr(unsafe.Pointer(&options)), uintptr(unsafe.Pointer(&info)))
	defer freeWinHTTPStrings(info.proxy, info.bypass)
	if ok == 0 {
		return nil, fmt.Errorf("WinHTTP 自动代理解析失败: %w", err)
	}
	switch info.accessType {
	case winHTTPAccessTypeNoProxy:
		return nil, nil
	case winHTTPAccessTypeNamedProxy:
		return parseWindowsProxyList(windows.UTF16PtrToString(info.proxy), target.Scheme)
	default:
		return nil, errUnusableWindowsProxy
	}
}

func freeWinHTTPStrings(values ...*uint16) {
	for _, value := range values {
		if value != nil {
			_, _, _ = globalFree.Call(uintptr(unsafe.Pointer(value)))
		}
	}
}
