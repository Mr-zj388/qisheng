//go:build e2e

package llmapi

import (
	"context"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

type transportTestPlugin struct {
	plugin
	transport http.RoundTripper
}

// NewWithTransportForTest 用内存 HTTP 传输测试实际协议处理器，允许假时钟推进 SSE。
func NewWithTransportForTest(version string, transport http.RoundTripper) sdk.Plugin {
	return &transportTestPlugin{plugin: plugin{version: version}, transport: transport}
}

func (p *transportTestPlugin) Manifest() *kernelv1.Manifest {
	manifest := p.plugin.Manifest()
	manifest.Dependencies = nil
	return manifest
}

func (p *transportTestPlugin) Start(_ context.Context, host sdk.Host) error {
	client := &http.Client{Transport: p.transport}
	host.Defer(func() error {
		client.CloseIdleConnections()
		return nil
	})
	modelsv1.RegisterProviderServer(host, &handler{client: client})
	return nil
}
