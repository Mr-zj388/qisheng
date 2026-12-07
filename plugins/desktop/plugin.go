package desktop

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

const activatePath = "/api/desktop/activate"
const openExternalLinkPath = "/api/desktop/open-external"

const webView2InstallHelp = "请从微软官网下载并安装 WebView2 Evergreen Runtime，然后重新启动奇胜。\n" +
	"https://developer.microsoft.com/en-us/microsoft-edge/webview2/"

type plugin struct {
	version         string
	dataDir         string
	webView2Version func() (string, error)
}

type windowOptions struct {
	loginURL      func(context.Context) (string, error)
	dataPath      string
	logger        *slog.Logger
	ready         chan<- struct{}
	activate      <-chan struct{}
	externalLinks <-chan externalLinkRequest
	directories   <-chan directoryRequest
	stop          func(context.Context) error
}

// New 创建桌面窗口与托盘插件。
func New(version, dataDir string) sdk.Plugin {
	return &plugin{version: version, dataDir: dataDir, webView2Version: detectWebView2Version}
}

func (p *plugin) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          "desktop",
		Version:     p.version,
		DisplayName: "桌面窗口",
		Description: "提供桌面窗口、托盘与窗口激活",
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
			{ServiceName: desktopv1.DialogService_ServiceDesc.ServiceName},
		},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: serverv1.HTTPService_ServiceDesc.ServiceName},
			{ServiceName: shellv1.ShellService_ServiceDesc.ServiceName},
			{ServiceName: authv1.LoginTokenService_ServiceDesc.ServiceName},
			{ServiceName: kernelv1.KernelService_ServiceDesc.ServiceName},
		},
		Http: &kernelv1.HTTPManifest{Enabled: true, LocalSocketPaths: []string{activatePath}},
	}
}

func (p *plugin) Start(ctx context.Context, host sdk.Host) error {
	version, err := p.webView2Version()
	if err != nil {
		return fmt.Errorf("无法检测 WebView2 Runtime（%w）。\n%s", err, webView2InstallHelp)
	}
	if version == "" {
		return fmt.Errorf("未找到 WebView2 Runtime。\n%s", webView2InstallHelp)
	}

	httpConn, err := host.Dependency(serverv1.HTTPService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	shellConn, err := host.Dependency(shellv1.ShellService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	authConn, err := host.Dependency(authv1.LoginTokenService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	kernelConn, err := host.Dependency(kernelv1.KernelService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}

	origin, err := serverv1.NewHTTPServiceClient(httpConn).GetOrigin(ctx, &serverv1.GetOriginRequest{})
	if err != nil {
		return fmt.Errorf("获取桌面窗口地址: %w", err)
	}
	entry, err := shellv1.NewShellServiceClient(shellConn).GetEntryPath(ctx, &shellv1.GetEntryPathRequest{})
	if err != nil {
		return fmt.Errorf("获取前端外壳入口: %w", err)
	}
	activate := make(chan struct{}, 1)
	externalLinks := make(chan externalLinkRequest)
	directories := make(chan directoryRequest)
	windowDone := make(chan struct{})
	ready := make(chan struct{})
	finished := make(chan error, 1)
	logger := host.Logger()
	stop := kernelv1.NewKernelServiceClient(kernelConn)
	issuer := authv1.NewLoginTokenServiceClient(authConn)
	options := windowOptions{
		loginURL: func(ctx context.Context) (string, error) {
			token, err := issuer.IssueLoginToken(ctx, &authv1.IssueLoginTokenRequest{Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP})
			if err != nil {
				return "", fmt.Errorf("签发桌面窗口登录令牌: %w", err)
			}
			return origin.GetOrigin() + entry.GetPath() + "#" + url.Values{"login": {token.GetToken()}}.Encode(), nil
		},
		dataPath:      filepath.Join(p.dataDir, "webview2"),
		logger:        logger,
		ready:         ready,
		activate:      activate,
		externalLinks: externalLinks,
		directories:   directories,
		stop: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, err := stop.StopKernel(ctx, &kernelv1.StopKernelRequest{})
			return err
		},
	}
	activateHTTP := activateHandler{activate: activate, logger: logger}
	linksHTTP := externalLinkHandler{requests: externalLinks, windowDone: windowDone, logger: logger}
	desktopv1.RegisterDialogServiceServer(host, &dialogHandler{requests: directories, windowDone: windowDone, logger: logger})
	httpx.RegisterRouteProvider(host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() == openExternalLinkPath {
			linksHTTP.ServeHTTP(w, r)
		} else {
			activateHTTP.ServeHTTP(w, r)
		}
	}))
	host.Go(func(ctx context.Context) error {
		err := runWindow(ctx, options)
		close(windowDone)
		if ctx.Err() == nil && err == nil {
			err = fmt.Errorf("桌面窗口提前退出")
		}
		finished <- err
		return err
	})
	select {
	case <-ready:
		return nil
	case err := <-finished:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}
