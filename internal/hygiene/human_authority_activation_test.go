// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hygiene

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// This replaces A's no-wiring guard as B adds admission calls. The STATIC
// property is no product activation, not correctness of conditional admission:
// that needs real-ingress behavioral tests and unchanged OFF baselines.
func TestHumanAuthorityHasNoProductionActivation(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	var constructors, fields int
	walk(t, root, func(rel, abs string) {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return
		}
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		support := strings.HasPrefix(rel, "internal/humanauthoritytest/")
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			if !support && strings.Contains(path, "/internal/humanauthoritytest") {
				t.Errorf("%s: product code imports human-authority fixture support", fset.Position(imp.Pos()))
			}
		}
		for _, decl := range f.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			constructor := fn != nil && fn.Recv == nil && fn.Name.Name == "NewWithHumanAuthorityForTest" &&
				rel == "internal/engine/human_authority.go"
			if constructor {
				constructors++
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				if !constructor {
					var targets []ast.Expr
					switch n := n.(type) {
					case *ast.AssignStmt:
						targets = n.Lhs
					case *ast.IncDecStmt:
						targets = []ast.Expr{n.X}
					case *ast.UnaryExpr:
						if n.Op == token.AND {
							targets = []ast.Expr{n.X}
						}
					}
					for _, target := range targets {
						ast.Inspect(target, func(n ast.Node) bool {
							if id, ok := n.(*ast.Ident); ok && (id.Name == "humanAuthorityPolicy" || id.Name == "humanAuthorityNonce") {
								t.Errorf("%s: policy inputs cannot change or escape after construction", fset.Position(id.Pos()))
							}
							return true
						})
					}
				}
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				if id.Name == "NewWithHumanAuthorityForTest" && !support &&
					(!constructor || id != fn.Name) {
					t.Errorf("%s: product reference to test-only policy constructor", fset.Position(id.Pos()))
				}
				if id.Name == "humanAuthorityPolicy" || id.Name == "humanAuthorityNonce" {
					if _, ok := decl.(*ast.GenDecl); ok && rel == "internal/engine/engine.go" {
						fields++
					} else if !constructor && (fn == nil || rel != "internal/engine/human_authority.go" ||
						(fn.Name.Name != "AdmitLegacyHumanAuthority" && fn.Name.Name != "admitHumanAuthorityActorLocked" &&
							fn.Name.Name != "admitHumanAuthorityOpLocked")) {
						t.Errorf("%s: policy may only be constructed once and read by admission", fset.Position(id.Pos()))
					}
				}
				if rel == "internal/core/human_authority.go" && (id.Name == "State" || id.Name == "Op") {
					t.Errorf("%s: admission inputs must not change State/Op or replay", fset.Position(id.Pos()))
				}
				return true
			})
		}
	})
	if constructors != 1 || fields != 1 {
		t.Fatalf("guard inspected %d constructors and %d policy input fields, want one of each", constructors, fields)
	}
}

// This is a static restriction on assigning or exporting an observation hook,
// not a claim about conditional runtime admission or decision counts.
func TestHumanAuthorityObserverIsTestOnly(t *testing.T) {
	fset := token.NewFileSet()
	fields := 0
	walk(t, repoRoot(t), func(rel, abs string) {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return
		}
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, _ := decl.(*ast.FuncDecl)
			reader := fn != nil && rel == "internal/engine/human_authority.go" && fn.Name.Name == "AdmitLegacyHumanAuthority"
			ast.Inspect(decl, func(n ast.Node) bool {
				var targets []ast.Expr
				switch n := n.(type) {
				case *ast.AssignStmt:
					targets = n.Lhs
				case *ast.KeyValueExpr:
					targets = []ast.Expr{n.Key}
				case *ast.UnaryExpr:
					if n.Op == token.AND {
						targets = []ast.Expr{n.X}
					}
				}
				for _, target := range targets {
					ast.Inspect(target, func(n ast.Node) bool {
						if id, ok := n.(*ast.Ident); ok && id.Name == "humanAuthorityObserver" {
							t.Errorf("%s: product code cannot assign or export the test observer", fset.Position(id.Pos()))
						}
						return true
					})
				}
				id, ok := n.(*ast.Ident)
				if !ok || id.Name != "humanAuthorityObserver" {
					return true
				}
				if _, declaration := decl.(*ast.GenDecl); declaration && rel == "internal/engine/engine.go" {
					fields++
				} else if !reader {
					t.Errorf("%s: observer is only declared and read, never configured by product code", fset.Position(id.Pos()))
				}
				return true
			})
		}
	})
	if fields != 1 {
		t.Fatalf("found %d observer fields, want one", fields)
	}
}
