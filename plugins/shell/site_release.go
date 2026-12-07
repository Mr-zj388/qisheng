//go:build !dev

package shell

import (
	"context"
	"html/template"

	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
)

func loadFrontend(contributions *shellv1.WebContributions) ([]byte, *siteContributions, error) {
	return loadEmbeddedFrontend(contributions)
}

func frontendPage(_ context.Context, page *template.Template) (*template.Template, error) {
	return page, nil
}
