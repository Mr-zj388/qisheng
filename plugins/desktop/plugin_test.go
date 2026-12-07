package desktop

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

func TestDesktopStartupWebView2Failures(t *testing.T) {
	probeErr := errors.New("无法读取运行时文件")
	for _, tc := range []struct {
		name  string
		err   error
		cause string
	}{
		{name: "缺少运行时", cause: "未找到 WebView2 Runtime"},
		{name: "无法检测运行时", err: probeErr, cause: "无法检测 WebView2 Runtime（无法读取运行时文件）"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			desktop := &plugin{version: "0.0.0-dev", webView2Version: func() (string, error) { return "", tc.err }}
			err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"desktop"}}, &loginDependencies{}, desktop)
			if err == nil || !strings.Contains(err.Error(), "关键插件 desktop 启动失败") ||
				!strings.Contains(err.Error(), tc.cause) || !strings.Contains(err.Error(), "下载并安装 WebView2 Evergreen Runtime") {
				t.Fatalf("应报告关键插件的启动失败原因和安装方式：%v", err)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Errorf("启动失败应保留探测错误：%v", err)
			}
		})
	}
}

func TestDesktopIssuesTokenAfterColdWebViewStartup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		deps := &loginDependencies{}
		navigated := make(chan string)
		original := runWindow
		runWindow = func(ctx context.Context, options windowOptions) error {
			time.Sleep(25 * time.Second) // 模拟低于内核启动超时的 WebView2 初始化。
			target, err := options.loginURL(ctx)
			if err != nil {
				return err
			}
			close(options.ready)
			time.Sleep(6 * time.Second) // 模拟页面及脚本加载后才兑换令牌。
			select {
			case navigated <- target:
			case <-ctx.Done():
			}
			<-ctx.Done()
			return nil
		}
		t.Cleanup(func() { runWindow = original })
		started := time.Now()
		desktop := &plugin{version: "0.0.0-dev", webView2Version: func() (string, error) { return "120.0.0.0", nil }}
		if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"desktop"}}, deps, desktop); err != nil {
			t.Fatal(err)
		}
		target, err := url.Parse(<-navigated)
		if err != nil || target.Scheme != "http" || target.Host != "127.0.0.1:12345" ||
			target.Path != "/" || target.RawQuery != "" || target.Fragment != "login=desktop-test-token" {
			t.Fatal("应以 URL 片段将桌面登录令牌传给本机外壳")
		}
		if elapsed := deps.issued.Sub(started); elapsed != 25*time.Second {
			t.Errorf("应在 WebView2 初始化完成时签发令牌，实际在启动后 %v 签发", elapsed)
		}
		if age := time.Since(deps.issued); age >= 30*time.Second || deps.client != commonv1.ClientKind_CLIENT_KIND_DESKTOP {
			t.Errorf("兑换时应为仍有效的桌面令牌，实际令牌年龄 %v，客户端 %v", age, deps.client)
		}
	})
}

type loginDependencies struct {
	authv1.UnimplementedLoginTokenServiceServer
	serverv1.UnimplementedHTTPServiceServer
	shellv1.UnimplementedShellServiceServer
	issued time.Time
	client commonv1.ClientKind
}

func (*loginDependencies) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "workspace",
		Provides: []*kernelv1.ServiceProvision{
			{ServiceName: authv1.LoginTokenService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.HTTPService_ServiceDesc.ServiceName},
			{ServiceName: shellv1.ShellService_ServiceDesc.ServiceName},
		},
	}
}

func (d *loginDependencies) Start(_ context.Context, host sdk.Host) error {
	authv1.RegisterLoginTokenServiceServer(host, d)
	serverv1.RegisterHTTPServiceServer(host, d)
	shellv1.RegisterShellServiceServer(host, d)
	return nil
}

func (d *loginDependencies) IssueLoginToken(_ context.Context, req *authv1.IssueLoginTokenRequest) (*authv1.IssueLoginTokenResponse, error) {
	d.issued = time.Now()
	d.client = req.GetClient()
	return &authv1.IssueLoginTokenResponse{Token: "desktop-test-token"}, nil
}

func (*loginDependencies) GetOrigin(context.Context, *serverv1.GetOriginRequest) (*serverv1.GetOriginResponse, error) {
	return &serverv1.GetOriginResponse{Origin: "http://127.0.0.1:12345"}, nil
}

func (*loginDependencies) GetEntryPath(context.Context, *shellv1.GetEntryPathRequest) (*shellv1.GetEntryPathResponse, error) {
	return &shellv1.GetEntryPathResponse{Path: "/"}, nil
}
