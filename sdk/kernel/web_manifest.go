package kernel

import (
	"fmt"
	"regexp"
	"strings"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
)

var (
	webEntryPath   = regexp.MustCompile(`^[a-zA-Z0-9_-]+(?:/[a-zA-Z0-9_-]+)*\.js$`)
	webPageSegment = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	webPageParam   = regexp.MustCompile(`^:[a-zA-Z][a-zA-Z0-9]*$`)
	webExport      = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
	webSectionID   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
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
	routes := make(map[string]string)
	for _, page := range web.GetPages() {
		route := page.GetRoute()
		normalized, err := normalizeWebPageRoute(id, route)
		if err != nil {
			return err
		}
		if !webExport.MatchString(page.GetExportName()) {
			return fmt.Errorf("插件页面 %q 必须声明有效的命名导出", route)
		}
		if previous, exists := routes[normalized]; exists {
			return fmt.Errorf("插件页面路径 %q 重复，与 %q 匹配相同的地址", route, previous)
		}
		routes[normalized] = route
	}
	navigation := make(map[string]bool)
	for _, item := range web.GetNavigation() {
		route := item.GetRoute()
		if strings.Contains(route, ":") {
			return fmt.Errorf("导航项 %q 不能指向带参数的页面", route)
		}
		if routes[route] == "" || strings.TrimSpace(item.GetLabel()) == "" || navigation[route] {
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

// normalizeWebPageRoute 校验页面路由并将参数段统一为冒号，供清单查重。
func normalizeWebPageRoute(id, route string) (string, error) {
	prefix := "/" + id
	if route == prefix {
		return route, nil
	}
	suffix, own := strings.CutPrefix(route, prefix+"/")
	if !own {
		return "", fmt.Errorf("插件页面 %q 必须位于 /%s 下", route, id)
	}
	segments := strings.Split(suffix, "/")
	params := make(map[string]bool)
	for i, segment := range segments {
		if strings.Contains(segment, ":") {
			if !webPageParam.MatchString(segment) {
				return "", fmt.Errorf("插件页面 %q 的参数段 %q 无效，必须使用 :<名称>，名称以英文字母开头且只含英文字母和数字", route, segment)
			}
			name := segment[1:]
			if params[name] {
				return "", fmt.Errorf("插件页面 %q 的参数名 %q 重复", route, name)
			}
			params[name] = true
			segments[i] = ":"
		} else if !webPageSegment.MatchString(segment) {
			return "", fmt.Errorf("插件页面 %q 必须位于 /%s 下，固定段 %q 只能包含英文字母、数字、短横线和下划线且不能为空", route, id, segment)
		}
	}
	return prefix + "/" + strings.Join(segments, "/"), nil
}
