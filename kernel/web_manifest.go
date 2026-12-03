package kernel

import (
	"fmt"
	"regexp"
	"strings"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
)

var (
	webEntryPath = regexp.MustCompile(`^[a-zA-Z0-9_-]+(?:/[a-zA-Z0-9_-]+)*\.js$`)
	webPagePath  = regexp.MustCompile(`^(?:/[a-zA-Z0-9_-]+)*$`)
	webExport    = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	webSectionID = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

func validateWebManifest(id string, web *kernelv1.WebManifest) error {
	if web == nil {
		return nil
	}
	if entry := web.GetEntry(); entry != "" {
		path, own := strings.CutPrefix(entry, "/plugins/"+id+"/")
		if !own || !webEntryPath.MatchString(path) {
			return fmt.Errorf("前端入口 %q 必须是本插件的 JavaScript 资源", entry)
		}
	}
	routes := make(map[string]bool)
	for _, page := range web.GetPages() {
		route := page.GetRoute()
		suffix, own := strings.CutPrefix(route, "/"+id)
		if !own || !webPagePath.MatchString(suffix) || !webExport.MatchString(page.GetExportName()) {
			return fmt.Errorf("插件页面 %q 必须位于 /%s 下并声明有效的命名导出", route, id)
		}
		if routes[route] {
			return fmt.Errorf("插件页面路径 %q 重复", route)
		}
		routes[route] = true
	}
	navigation := make(map[string]bool)
	for _, item := range web.GetNavigation() {
		route := item.GetRoute()
		if !routes[route] || strings.TrimSpace(item.GetLabel()) == "" || navigation[route] {
			return fmt.Errorf("导航项 %q 必须有名称并指向唯一的已声明页面", route)
		}
		navigation[route] = true
	}
	sections := make(map[string]bool)
	for _, section := range web.GetSettings() {
		name := section.GetId()
		if !webSectionID.MatchString(name) || strings.TrimSpace(section.GetLabel()) == "" ||
			!webExport.MatchString(section.GetExportName()) || sections[name] {
			return fmt.Errorf("设置分区 %q 必须有唯一的 ID、名称和有效的命名导出", name)
		}
		sections[name] = true
	}
	return nil
}
