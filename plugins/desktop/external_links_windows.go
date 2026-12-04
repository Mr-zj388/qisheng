package desktop

import (
	_ "embed"
	"net/url"
	"strings"

	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/sys/windows"
)

//go:embed external_links.js
var openExternalLinksScript string

func openNewWindowRequest(origin string, source *application.OriginInfo, message string) error {
	target, ok := strings.CutPrefix(message, "qisheng:open-external:")
	if !ok || source == nil || source.Origin != source.TopOrigin {
		return nil
	}
	page, err := url.Parse(source.Origin)
	if err != nil || page.Scheme+"://"+page.Host != origin {
		return nil
	}
	link, err := url.Parse(target)
	if err != nil || (link.Scheme != "https" && link.Scheme != "http") || link.Hostname() == "" {
		return nil
	}
	address, err := windows.UTF16PtrFromString(link.String())
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, address, nil, nil, windows.SW_SHOWNORMAL)
}
