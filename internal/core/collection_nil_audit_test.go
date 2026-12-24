// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"strings"
	"testing"
)

// Diagnostic inventory before choosing a canonical collection form. A nil
// comparison on an Op may mean omitted input; that is not permission to retain
// the same distinction in persisted State. Locals still require caller review.
func TestInventoryProductionCollectionNilComparisons(t *testing.T) {
	fset, files, info, pkg := loadFoldGuardPackage(t)
	reachable := map[types.Object]bool{}
	seen := map[types.Type]bool{}
	var visit func(types.Type)
	visit = func(typ types.Type) {
		typ = types.Unalias(typ)
		if seen[typ] {
			return
		}
		seen[typ] = true
		switch typ := typ.Underlying().(type) {
		case *types.Pointer:
			visit(typ.Elem())
		case *types.Slice:
			visit(typ.Elem())
		case *types.Array:
			visit(typ.Elem())
		case *types.Map:
			visit(typ.Elem())
		case *types.Struct:
			for i := range typ.NumFields() {
				field := typ.Field(i)
				if field.Exported() {
					reachable[field] = true
					visit(field.Type())
				}
			}
		}
	}
	visit(pkg.Scope().Lookup("State").Type())
	count := 0
	for _, file := range files {
		ast.Inspect(file, func(node ast.Node) bool {
			comparison, ok := node.(*ast.BinaryExpr)
			if !ok || comparison.Op != token.EQL && comparison.Op != token.NEQ {
				return true
			}
			expr := comparison.X
			nilExpr, ok := comparison.Y.(*ast.Ident)
			if !ok || nilExpr.Name != "nil" {
				expr = comparison.Y
				nilExpr, ok = comparison.X.(*ast.Ident)
				if !ok || nilExpr.Name != "nil" {
					return true
				}
			}
			typ := info.TypeOf(expr)
			if typ == nil {
				return true
			}
			kind := ""
			switch typ.Underlying().(type) {
			case *types.Slice:
				kind = "slice"
			case *types.Map:
				kind = "map"
			default:
				return true
			}
			origin := "op/local: inspect callers"
			if selector, ok := expr.(*ast.SelectorExpr); ok {
				if selection := info.Selections[selector]; selection != nil && reachable[selection.Obj()] {
					origin = "State-reachable field"
				}
			}
			var text strings.Builder
			if err := format.Node(&text, fset, comparison); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s %s [%s]: %s", fset.Position(comparison.Pos()), kind, origin, text.String())
			count++
			return true
		})
	}
	if count == 0 {
		t.Fatal("inventory failed to find known production nil comparisons")
	}
	t.Logf("collection nil comparisons: %d", count)
}
