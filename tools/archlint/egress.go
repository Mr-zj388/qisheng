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
		return isHTTPTransport(info.TypeOf(n))
	case *ast.ValueSpec:
		return len(n.Values) == 0 && n.Type != nil && isHTTPTransport(info.TypeOf(n.Type))
	case *ast.CallExpr:
		if ident, ok := ast.Unparen(n.Fun).(*ast.Ident); ok && info.Uses[ident] == types.Universe.Lookup("new") && len(n.Args) == 1 {
			return isHTTPTransport(info.TypeOf(n.Args[0]))
		}
		return info.Types[n.Fun].IsType() && isHTTPTransport(info.TypeOf(n.Fun))
	}
	return false
}

func isHTTPTransport(t types.Type) bool {
	named, ok := types.Unalias(t).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "Transport"
}
