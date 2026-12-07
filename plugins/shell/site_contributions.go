package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"html/template"
	"slices"
	"strings"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type siteContributions struct {
	ImportMap template.HTML
	Plugins   template.JS
}

type siteImportMap struct {
	Imports map[string]string `json:"imports"`
}

func readSharedModules() (siteImportMap, error) {
	built, err := site.ReadFile("site/dist/shared-modules.json")
	if err != nil {
		return siteImportMap{}, fmt.Errorf("读取共享前端模块映射: %w", err)
	}
	var importMap siteImportMap
	if err := json.Unmarshal(built, &importMap); err != nil {
		return siteImportMap{}, fmt.Errorf("解析共享前端模块映射: %w", err)
	}
	if len(importMap.Imports) == 0 {
		return siteImportMap{}, fmt.Errorf("共享前端模块映射为空")
	}
	return importMap, nil
}

func readWebContributions(ctx context.Context, client kernelv1.PluginServiceClient, homeRoute string) (*shellv1.WebContributions, error) {
	list, err := client.ListPlugins(ctx, &kernelv1.ListPluginsRequest{})
	if err != nil {
		return nil, fmt.Errorf("读取插件界面贡献: %w", err)
	}
	contributions := &shellv1.WebContributions{
		Plugins: make(map[string]*kernelv1.WebManifest), HomeRoute: homeRoute,
	}
	for _, plugin := range list.GetPlugins() {
		manifest := plugin.GetManifest()
		if web := manifest.GetWeb(); web != nil {
			contributions.Plugins[manifest.GetId()] = web
		}
	}
	if homeRoute != "" {
		if strings.Contains(homeRoute, ":") {
			return nil, fmt.Errorf("配置 homeRoute %q 不能指向带参数的页面", homeRoute)
		}
		pluginID, _, _ := strings.Cut(strings.TrimPrefix(homeRoute, "/"), "/")
		if !slices.ContainsFunc(contributions.Plugins[pluginID].GetPages(), func(page *kernelv1.WebPage) bool {
			return page.GetRoute() == homeRoute
		}) {
			return nil, fmt.Errorf("配置 homeRoute %q 必须指向当前组合中已声明的插件页面", homeRoute)
		}
	}
	return contributions, nil
}

func encodeSiteContributions(contributions *shellv1.WebContributions, importMap siteImportMap) (*siteContributions, error) {
	for id, web := range contributions.GetPlugins() {
		if entry := web.GetEntry(); entry != "" {
			importMap.Imports["@qisheng/plugin-"+id] = entry
		}
	}
	imports, err := json.Marshal(importMap)
	if err != nil {
		return nil, fmt.Errorf("编码前端模块映射: %w", err)
	}
	plugins, err := protojson.Marshal(contributions)
	if err != nil {
		return nil, fmt.Errorf("编码插件界面贡献: %w", err)
	}
	// 经过 JSON 的 HTML 转义后，数据可安全放入 script 元素。
	escaped, err := json.Marshal(json.RawMessage(plugins))
	if err != nil {
		return nil, fmt.Errorf("转义插件界面贡献: %w", err)
	}
	// html/template 把 importmap 当作普通 HTML 文本。Marshal 已转义 HTML
	// 特殊字符，直接输出 JSON 可避免双引号被再次编码成实体。
	return &siteContributions{ImportMap: template.HTML(imports), Plugins: template.JS(escaped)}, nil
}
