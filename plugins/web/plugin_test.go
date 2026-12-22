package web_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/web"
	"github.com/Mr-zj388/qisheng/sdk"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"web": func(json.RawMessage) (sdk.Plugin, error) { return web.New("0.0.0"), nil },
	})
}

// 通过本地代理模拟不同域名的服务器，不依赖公网 DNS 和特权端口。
type proxy struct {
	egressv1.UnimplementedEgressServiceServer
	address string
	t       *testing.T
}

func (*proxy) Manifest() *kernelv1.Manifest { return plugintest.NewEgress().Manifest() }
func (p *proxy) Start(_ context.Context, h sdk.Host) error {
	egressv1.RegisterEgressServiceServer(h, p)
	return nil
}
func (p *proxy) ResolveRoute(_ context.Context, req *egressv1.ResolveRouteRequest) (*egressv1.ResolveRouteResponse, error) {
	if strings.Contains(req.GetUrl(), "#") {
		p.t.Error("出网路由不应收到首跳或重定向 URL 的片段")
	}
	return &egressv1.ResolveRouteResponse{ProxyUrl: p.address}, nil
}

type caller struct {
	sdk.Host
	id string
}

func (c *caller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: c.id, Version: "0.0.0", Dependencies: []*kernelv1.ServiceDependency{{ServiceName: toolsv1.ToolProvider_ServiceDesc.ServiceName}}}
}
func (c *caller) Start(_ context.Context, h sdk.Host) error { c.Host = h; return nil }

func (c *caller) execute(t *testing.T) toolsv1.ToolProvider_ExecuteToolClient {
	t.Helper()
	providers, err := c.Providers(toolsv1.ToolProvider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 {
		t.Fatal(err)
	}
	stream, err := toolsv1.NewToolProviderClient(providers[0].Conn).ExecuteTool(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = stream.Send(&toolsv1.ExecuteToolRequest{Frame: &toolsv1.ExecuteToolRequest_Start{Start: &toolsv1.Execution{
		CallId: "fetch", Name: "web_fetch", RawArguments: `{"url":"http://BÜCHER.example.:080/start?token=first#secret%2Ffirst"}`,
	}}})
	// 未授权时服务端可在首帧送达前结束流，最终状态由 Recv 返回。
	if err != nil && err != io.EOF {
		t.Fatal(err)
	}
	return stream
}

func TestRedirectOrigin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("Referer")) != 0 {
			t.Errorf("%s 收到了前跳 Referer", r.URL.Path)
		}
		switch r.URL.Path {
		case "/start":
			http.Redirect(w, r, "http://xn--bcher-kva.example/next?token=second#secret%2Fnext", http.StatusFound)
		case "/next":
			http.Redirect(w, r, "http://xn--bcher-kva.example:8080/private#secret%2Fend", http.StatusFound)
		default:
			t.Error("未获批准即访问了另一端口")
		}
	}))
	defer srv.Close()
	tools, other := &caller{id: "tools"}, &caller{id: "other"}
	opts := plugintest.Options{CriticalPluginIDs: []string{"web", "tools", "other", "egress"}}
	if err := plugintest.Start(t, opts, &proxy{address: srv.URL, t: t}, plugintest.WithHelper("web", nil), tools, other); err != nil {
		t.Fatal(err)
	}
	if _, err := other.execute(t).Recv(); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("绕过 tools 执行 %v", err)
	}
	stream := tools.execute(t)
	frame, err := stream.Recv()
	if err != nil || frame.GetDestination() != "http://xn--bcher-kva.example:8080/private" {
		t.Fatal(frame, err)
	}
	if err := stream.Send(&toolsv1.ExecuteToolRequest{Frame: &toolsv1.ExecuteToolRequest_DestinationAllowed{DestinationAllowed: false}}); err != nil {
		t.Fatal(err)
	}
	frame, err = stream.Recv()
	if err != nil || !frame.GetIsError() || frame.GetText() != "网页请求失败" {
		t.Fatal(frame, err)
	}
}
