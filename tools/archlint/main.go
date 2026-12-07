package main

import (
	"fmt"
	"os"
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
	if len(os.Args) == 2 && os.Args[1] == "check-plugin-layers" {
		if err := checkPluginLayers("plugins", pluginLayers); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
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
	case "sdk", "pkg", "plugins":
	default:
		return nil, nil
	}
	pluginID, _, _ := strings.Cut(subpath, "/")
	for _, file := range pass.Files {
		isTest := strings.HasSuffix(pass.Fset.PositionFor(file.Package, false).Filename, "_test.go")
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
			if rule := violatedRule(layer, relative, pluginID, imported, isTest); rule != "" {
				pass.ReportRangef(spec.Path, "%s：%s 导入了 %s", rule, importer, imported)
			}
		}
	}
	return nil, nil
}

func violatedRule(layer, relative, pluginID, imported string, isTest bool) string {
	target, local := strings.CutPrefix(imported, modulePath+"/")
	if !local && imported != modulePath {
		return ""
	}
	targetPluginPath, isPlugin := strings.CutPrefix(target, "plugins/")
	switch layer {
	case "sdk", "pkg":
		if isPlugin {
			return "内核、SDK 和工具层不得导入插件包"
		}
		if layer == "sdk" {
			isKernel := relative == "sdk/kernel" || strings.HasPrefix(relative, "sdk/kernel/")
			isPlugintest := relative == "sdk/plugintest" || strings.HasPrefix(relative, "sdk/plugintest/")
			targetIsKernel := target == "sdk/kernel" || strings.HasPrefix(target, "sdk/kernel/")
			if !isKernel && !isPlugintest && targetIsKernel {
				return "除 sdk/plugintest 外，SDK 不得导入内核包"
			}
			if target != "sdk" && !strings.HasPrefix(target, "sdk/") {
				return "平台模块不得导入应用模块的包"
			}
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
		if pluginLayers[pluginID] == business && (target == "internal" || strings.HasPrefix(target, "internal/")) {
			switch target {
			case "internal/fakemodel", "internal/modeltest", "internal/testpath":
				if isTest {
					return ""
				}
			}
			return "业务层插件仅可在测试文件中导入登记的根目录 internal 测试替身"
		}
		if pluginLayers[pluginID] == business {
			switch target {
			case "sdk/tracecontext", "sdk/egresshttp", "sdk/devweb":
				return "业务层插件不得导入平台底层辅助包"
			}
		}
		if contract, ok := strings.CutPrefix(target, "sdk/gen/go/"); ok && pluginLayers[pluginID] == framework {
			owner, version, _ := strings.Cut(contract, "/")
			if version == "v1" && owner != "common" && owner != "kernel" && pluginLayers[owner] != framework {
				return "框架层插件不得导入业务插件的契约"
			}
		}
	}
	return ""
}
