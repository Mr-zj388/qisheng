package main

import (
	"fmt"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/singlechecker"
)

const modulePath = "github.com/Mr-zj388/qisheng"

var analyzer = &analysis.Analyzer{
	Name:             "archlint",
	Doc:              "检查奇胜的 Go 包依赖与插件出网规则",
	Run:              run,
	RunDespiteErrors: true,
}

func main() {
	singlechecker.Main(analyzer)
}

func run(pass *analysis.Pass) (any, error) {
	if len(pass.Files) == 0 {
		return nil, nil
	}
	importer := pass.Pkg.Path()
	// Go 为测试生成的入口会导入被测包和外部测试包。
	if pass.Pkg.Name() == "main" && strings.HasSuffix(importer, ".test") {
		return nil, nil
	}
	relative, ok := strings.CutPrefix(importer, modulePath+"/")
	if !ok {
		return nil, nil
	}
	// 外部测试包使用带 _test 后缀的导入路径，源码仍位于被测包的目录。
	var testedPackage string
	if candidate, ok := strings.CutSuffix(importer, "_test"); ok {
		filename := pass.Fset.PositionFor(pass.Files[0].Package, false).Filename
		if filepath.Base(filepath.Dir(filename)) == path.Base(candidate) {
			testedPackage = candidate
			relative = strings.TrimSuffix(relative, "_test")
		}
	}
	layer, subpath, _ := strings.Cut(relative, "/")
	switch layer {
	case "kernel", "sdk", "pkg", "plugins":
	default:
		return nil, nil
	}
	pluginID, _, _ := strings.Cut(subpath, "/")
	for _, file := range pass.Files {
		if layer == "plugins" {
			checkEgress(pass, file)
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, fmt.Errorf("解析 %s 的导入路径 %s: %w", importer, spec.Path.Value, err)
			}
			if layer == "pkg" && imported == testedPackage {
				continue
			}
			if rule := violatedRule(layer, pluginID, imported); rule != "" {
				pass.ReportRangef(spec.Path, "%s：%s 导入了 %s", rule, importer, imported)
			}
		}
	}
	return nil, nil
}

func violatedRule(layer, pluginID, imported string) string {
	target, local := strings.CutPrefix(imported, modulePath+"/")
	if !local && imported != modulePath {
		return ""
	}
	targetPluginPath, isPlugin := strings.CutPrefix(target, "plugins/")
	switch layer {
	case "kernel", "sdk", "pkg":
		if isPlugin {
			return "内核、SDK 和工具层不得导入插件包"
		}
		if layer == "pkg" {
			return "工具层仅可依赖标准库和第三方库"
		}
	case "plugins":
		if pluginID == "" {
			return ""
		}
		if targetPluginID, _, _ := strings.Cut(targetPluginPath, "/"); isPlugin && targetPluginID != pluginID {
			return "插件不得导入其他插件的包，应通过生成的契约调用"
		}
		if contract, ok := strings.CutPrefix(target, "gen/go/"); ok && isFrameworkPlugin(pluginID) {
			owner, version, _ := strings.Cut(contract, "/")
			if version == "v1" && owner != "common" && owner != "kernel" && !isFrameworkPlugin(owner) {
				return "框架层插件不得导入业务插件的契约"
			}
		}
	}
	return ""
}

func isFrameworkPlugin(id string) bool {
	switch id {
	case "storage", "server", "auth", "secrets", "egress", "scheduler", "notifications", "shell", "system", "desktop":
		return true
	default:
		return false
	}
}
