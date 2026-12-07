//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"embed"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/frontend"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

func init() {
	if os.Getenv("QISHENG_E2E_TEST_PAGES") != "1" {
		return
	}
	load := loadProfile
	loadProfile = func(name string) ([]profiles.Plugin, error) {
		selection, err := load(name)
		if err != nil || name != "headless" {
			return selection, err
		}
		// 让浏览器夹具等到页面的 RouteProvider 发布后再发起请求。
		return append(selection, profiles.Plugin{ID: "testplugin", Critical: true}), nil
	}
	builtins := builtinPlugins
	builtinPlugins = func(dataDir string, instance *datadir.Instance) []sdk.Plugin {
		return append(builtins(dataDir, instance), pageProbe{})
	}
}

type pageProbe struct{}

var pageProbeEntry = fmt.Sprintf("/plugins/testplugin/assets/pages-%x.js", sha256.Sum256([]byte(pageProbeModule)))

func (pageProbe) Manifest() *kernelv1.Manifest {
	entry := frontend.Entry("testplugin", embed.FS{})
	if entry == "" {
		entry = pageProbeEntry
	}
	return &kernelv1.Manifest{
		Id:          "testplugin",
		Version:     version,
		DisplayName: "页面路由测试插件",
		Web: &kernelv1.WebManifest{
			Entry: entry,
			Pages: []*kernelv1.WebPage{
				{Route: "/testplugin/items/:itemId", ExportName: "ItemPage"},
				{Route: "/testplugin/items/new", ExportName: "NewItemPage"},
			},
		},
		Provides: []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
	}
}

func (pageProbe) Start(_ context.Context, host sdk.Host) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+pageProbeEntry, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeContent(w, r, "pages.js", time.Time{}, strings.NewReader(pageProbeModule))
	})
	httpx.RegisterRouteProvider(host, mux)
	return nil
}

const pageProbeModule = `
import { createElement } from "react";
import { Link, useParams } from "react-router";

export function ItemPage() {
  const { itemId } = useParams();
  return createElement("section", null,
    createElement("h1", null, "测试条目 " + itemId),
    createElement(Link, { to: "/testplugin/items/new" }, "新建测试条目"));
}

export function NewItemPage() {
  return createElement("h1", null, "新建测试条目");
}
`
