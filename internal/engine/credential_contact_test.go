// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// A direct state lookup used to authenticate several observing calls without
// resetting the private mailbox recovery clock. Only these writer methods may
// bypass the live authentication seam.
func TestAgentTokenLookupsRouteThroughCredentialContact(t *testing.T) {
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{
		"credential_contact.go:credentialAgent": true,
		"human.go:humanAgentLocked":             true, // cached internal operator token
		"human.go:HumanTouch":                   true, // cached internal operator token
	}
	set := token.NewFileSet()
	for _, file := range files {
		name := file.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || allowed[name+":"+fn.Name.Name] {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if sel, ok := node.(*ast.SelectorExpr); ok && sel.Sel.Name == "AgentByToken" {
					t.Errorf("%s: authenticate through credentialAgent so the recovery clock sees the caller", set.Position(sel.Pos()))
				}
				return true
			})
		}
	}
}
