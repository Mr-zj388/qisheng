package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"
)

var openBrowser = func(target string) error {
	address, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, address, nil, nil, windows.SW_SHOWNORMAL)
}

func newOpenCommand() *cobra.Command {
	var dataDir string
	cmd := &cobra.Command{
		Use:   "open",
		Short: "在系统浏览器中打开正在运行的奇胜",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := datadir.Resolve(dataDir)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
			defer cancel()
			target, err := requestBrowserLoginURL(ctx, dir)
			if err != nil {
				return err
			}
			if err := openBrowser(target); err != nil {
				return fmt.Errorf("打开系统浏览器: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "", "数据目录（其次用 QISHENG_DATA_DIR，默认 %LOCALAPPDATA%\\Qisheng）")
	return cmd
}

func requestBrowserLoginURL(ctx context.Context, dataDir string) (string, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return datadir.DialContext(ctx, dataDir)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://qisheng/api/auth/login-token", nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("无法连接运行中的奇胜，请先运行 qisheng serve 或启动桌面版: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("申请登录令牌失败（HTTP %d）", response.StatusCode)
	}
	var body struct {
		Code int `json:"code"`
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil || body.Code != http.StatusOK || body.Data.Token == "" {
		return "", fmt.Errorf("运行中的奇胜返回了无效的登录响应")
	}
	origin, err := url.Parse(response.Header.Get(datadir.HTTPOriginHeader))
	if err != nil || origin.Scheme != "http" || origin.Hostname() != "127.0.0.1" {
		return "", fmt.Errorf("运行中的奇胜返回了无效的浏览器地址")
	}
	port, err := strconv.ParseUint(origin.Port(), 10, 16)
	if err != nil || port == 0 {
		return "", fmt.Errorf("运行中的奇胜返回了无效的浏览器端口")
	}
	target := url.URL{Scheme: "http", Host: origin.Host, Path: "/", Fragment: url.Values{"login": {body.Data.Token}}.Encode()}
	return target.String(), nil
}
