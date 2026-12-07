package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// registeredRoutes parses every non-test .go file under dir and collects the
// Go 1.22 method-qualified route patterns passed to x.Handle or
// x.HandleFunc, returning them as "METHOD /path" keys. Patterns without a
// method prefix (the legacy form) are ignored: the facades all use the
// method-qualified form and a bare pattern would not map onto an operation.
func registeredRoutes(dir string) (map[string]bool, error) {
	out := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			pattern, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			method, rest, ok := strings.Cut(strings.TrimSpace(pattern), " ")
			if !ok || !httpMethods[strings.ToLower(method)] {
				return true
			}
			out[strings.ToUpper(method)+" "+strings.TrimSpace(rest)] = true
			return true
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no method-qualified routes found in %s", dir)
	}
	return out, nil
}
