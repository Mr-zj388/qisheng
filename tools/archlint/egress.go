package main

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
)

func checkEgress(pass *analysis.Pass, file *ast.File) {
	exemptions := make(map[int]bool)
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if reason, ok := strings.CutPrefix(comment.Text, "//egress:exempt "); ok && strings.TrimSpace(reason) != "" {
				exemptions[pass.Fset.PositionFor(comment.Pos(), false).Line] = true
			}
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if !usesBareHTTP(pass.TypesInfo, node) {
			return true
		}
		line := pass.Fset.PositionFor(node.Pos(), false).Line
		if !exemptions[line] && !exemptions[line-1] {
			pass.ReportRangef(node, "插件出网须使用 sdk/egress.NewClient，自管传输须写明 //egress:exempt 原因")
		}
		return true
	})
}

func usesBareHTTP(info *types.Info, node ast.Node) bool {
	switch n := node.(type) {
	case *ast.Ident:
		obj := info.Uses[n]
		if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != "net/http" || obj.Parent() != obj.Pkg().Scope() {
			return false
		}
		switch obj.Name() {
		case "DefaultClient", "DefaultTransport", "Get", "Head", "Post", "PostForm":
			return true
		}
	case *ast.CompositeLit:
		switch httpType(info.TypeOf(n)) {
		case "Transport":
			return true
		case "Client":
			for i, element := range n.Elts {
				if field, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Transport" {
						return isNilTransport(info, field.Value)
					}
				} else if i == 0 {
					// http.Client 的首个字段是 Transport。
					return isNilTransport(info, element)
				}
			}
			return true
		}
	case *ast.ValueSpec:
		if len(n.Values) == 0 && n.Type != nil {
			return httpType(info.TypeOf(n.Type)) != ""
		}
	case *ast.CallExpr:
		if ident, ok := ast.Unparen(n.Fun).(*ast.Ident); ok && info.Uses[ident] == types.Universe.Lookup("new") &&
			len(n.Args) == 1 && info.Types[n.Args[0]].IsType() {
			return httpType(info.TypeOf(n.Args[0])) != ""
		}
		return info.Types[n.Fun].IsType() && httpType(info.TypeOf(n.Fun)) == "Transport"
	}
	return false
}

func httpType(t types.Type) string {
	named, ok := types.Unalias(t).(*types.Named)
	if ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" {
		switch name := named.Obj().Name(); name {
		case "Client", "Transport":
			return name
		}
	}
	return ""
}

func isNilTransport(info *types.Info, expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	if info.Types[expr].IsNil() {
		return true
	}
	call, ok := expr.(*ast.CallExpr)
	return ok && len(call.Args) == 1 && info.Types[call.Fun].IsType() &&
		types.IsInterface(info.TypeOf(call.Fun)) && isNilTransport(info, call.Args[0])
}
