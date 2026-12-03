//go:build !dev

package shell

import (
	"context"
	"html/template"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
)

func loadFrontend(ctx context.Context, client kernelv1.PluginServiceClient) ([]byte, *siteContributions, error) {
	return loadEmbeddedFrontend(ctx, client)
}

func frontendPage(_ context.Context, page *template.Template) (*template.Template, error) {
	return page, nil
}
