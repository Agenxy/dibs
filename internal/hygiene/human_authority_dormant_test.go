// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hygiene

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"
)

// Part A is intentionally a dormant model, unlike a gate someone forgot to
// wire. This is a STATIC property: no production reference outside its own
// definition, and no State/Op field or method added there. B must replace this
// guard with real-ingress compatibility/activation tests when it adds wiring.
// It is not a substitute for those conditional behavioral tests.
func TestHumanAuthorityModelHasNoProductionWiring(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	var found bool
	walk(t, root, func(rel, abs string) {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return
		}
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		model := rel == "internal/core/human_authority.go"
		ast.Inspect(f, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			if model {
				if id.Name == "AdmitHumanAuthority" {
					found = true
				}
				if id.Name == "State" || id.Name == "Op" {
					t.Errorf("%s: Part A must not change State/Op or replay", fset.Position(id.Pos()))
				}
			} else if strings.HasPrefix(id.Name, "HumanAuthority") ||
				strings.HasPrefix(id.Name, "humanAuthority") || id.Name == "AdmitHumanAuthority" {
				t.Errorf("%s: Part A model must have no production caller, activation or persisted field",
					fset.Position(id.Pos()))
			}
			return true
		})
	})
	if !found {
		t.Fatal("guard did not inspect the decision definition")
	}
}
