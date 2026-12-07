//go:build e2e

package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
)

func init() {
	if os.Getenv("QISHENG_E2E_SETTINGS") != "1" {
		return
	}
	// 组合顺序和分区 ID 顺序都与设置页的预期展示顺序不同。
	probes := []settingsProbe{
		{id: "settingsz", sections: []*kernelv1.WebSettingsSection{
			{Id: "general", Label: "第二个插件的设置", ExportName: "WrappedSettings"},
		}},
		{id: "settingsa", sections: []*kernelv1.WebSettingsSection{
			{Id: "z-first", Label: "测试常规设置", ExportName: "GeneralSettings"},
			{Id: "a-second", Label: "测试故障设置", ExportName: "FailingSettings"},
			{Id: "missing", Label: "测试缺失导出", ExportName: "MissingSettings"},
		}},
	}
	loadProfile = func(name string) ([]profiles.Plugin, error) {
		selection, err := profiles.Load(name)
		if err != nil || name != "headless" {
			return selection, err
		}
		for _, probe := range probes {
			selection = append(selection, profiles.Plugin{ID: probe.id})
		}
		return selection, nil
	}
	builtins := builtinPlugins
	builtinPlugins = func(dataDir string, instance *datadir.Instance) []sdk.Plugin {
		plugins := builtins(dataDir, instance)
		for _, probe := range probes {
			plugins = append(plugins, probe)
		}
		return plugins
	}
}

type settingsProbe struct {
	id       string
	sections []*kernelv1.WebSettingsSection
}

func (p settingsProbe) entry() string {
	return fmt.Sprintf("/plugins/%s/assets/settings-%x.js", p.id, sha256.Sum256([]byte(settingsModule)))
}

func (p settingsProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:          p.id,
		Version:     version,
		DisplayName: "设置分区测试插件",
		Web:         &kernelv1.WebManifest{Entry: p.entry(), Settings: p.sections},
		Provides:    []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
	}
}

func (p settingsProbe) Start(_ context.Context, host sdk.Host) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+p.entry(), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeContent(w, r, "settings.js", time.Time{}, strings.NewReader(settingsModule))
	})
	httpx.RegisterRouteProvider(host, mux)
	return nil
}

// 通过与普通插件相同的 import map 解析 React 和 UI SDK。
const settingsModule = `
import { createElement, memo, useState } from "react";
import { AppPluginState } from "@qisheng/ui-sdk";

export function GeneralSettings() {
  const [count, setCount] = useState(0);
  return createElement("div", null,
    createElement(AppPluginState, { state: 3 }),
    createElement("input", { "aria-label": "分区草稿" }),
    createElement("button", { onClick: () => setCount(count + 1) }, "计数 " + count));
}

export const WrappedSettings = memo(GeneralSettings);

export function FailingSettings() {
  const [failed, setFailed] = useState(false);
  if (failed) throw new Error("测试分区的渲染故障");
  return createElement("button", { onClick: () => setFailed(true) }, "触发渲染故障");
}
`
