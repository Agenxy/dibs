// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hygiene

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

func TestTLSConfigIsConstructedAtTheBoardPolicy(t *testing.T) {
	root := repoRoot(t)
	const constructor = "internal/transport/tls.go"
	seen := 0
	walk(t, root, func(rel, abs string) {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		atPolicy := filepath.ToSlash(rel) == constructor
		binding := ""
		for _, imported := range file.Imports {
			if imported.Path.Value == `"crypto/tls"` {
				binding = "tls"
				if imported.Name != nil {
					binding = imported.Name.Name
				}
				break
			}
		}
		if binding == "" {
			return
		}
		ast.Inspect(file, func(node ast.Node) bool {
			var config ast.Expr
			switch n := node.(type) {
			case *ast.CompositeLit:
				config = n.Type
			case *ast.ValueSpec:
				config = n.Type
			case *ast.TypeSpec:
				config = n.Type
			case *ast.CallExpr:
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "new" && len(n.Args) == 1 {
					config = n.Args[0]
				}
			case *ast.AssignStmt:
				if !atPolicy {
					for _, lhs := range n.Lhs {
						if field, ok := lhs.(*ast.SelectorExpr); ok &&
							(field.Sel.Name == "CurvePreferences" || field.Sel.Name == "MinVersion") {
							t.Errorf("%s: TLS key exchange and version policy belong in %s",
								fset.Position(field.Pos()), constructor)
						}
					}
				}
			}
			if namesTLSConfig(config, binding) {
				if !atPolicy {
					t.Errorf("%s: construct board TLS with transport.BoardTLSConfig", fset.Position(node.Pos()))
				} else {
					seen++
				}
			}
			return true
		})
	})
	if seen != 1 {
		t.Fatalf("expected one direct tls.Config construction in %s, found %d", constructor, seen)
	}
}

func namesTLSConfig(expr ast.Expr, binding string) bool {
	switch typ := expr.(type) {
	case *ast.SelectorExpr:
		pkg, ok := typ.X.(*ast.Ident)
		return ok && pkg.Name == binding && typ.Sel.Name == "Config"
	case *ast.Ident:
		return binding == "." && typ.Name == "Config"
	}
	return false
}
