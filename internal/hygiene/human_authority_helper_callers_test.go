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

// This guards exactly WHO can call a private helper, a static property. It
// cannot prove the caller admits first; real route/FIFO tests guard that order.
func TestHumanAuthorityRelayHelperCallersAreClassified(t *testing.T) {
	assertHumanAuthorityHelperCallers(t, map[string][]string{
		"relayKey":                   {"humanAPI.challenge", "humanAPI.session", "humanAPI.signed", "humanAPI.sessionKey"},
		"signed":                     {"humanAPI.session", "humanAPI.answer"},
		"sessionKey":                 {"humanAPI.delivery", "humanAPI.stream", "humanAPI.answer", "humanRelayHeartbeat"},
		"revokeMissingLegacySession": {"humanAPI.sessionKey"},
		"initialHumanNotices":        {"humanAPI.stream"},
	})
}

func TestHumanAuthorityBrowserHelperCallersAreClassified(t *testing.T) {
	assertHumanAuthorityHelperCallers(t, map[string][]string{
		"godViewAuthorized":          {"authGate.wrap"},
		"adminHash":                  {"authGate.godViewAuthorized", "authGate.wrap", "authGate.checkAdmin"},
		"checkAdmin":                 {"humanAPI.enrollManual", "authGate.wrap"},
		"mintBootstrap":              {"authGate.presenceBootstrap", "authGate.wrap"},
		"redeemBootstrap":            {"authGate.wrap"},
		"sessionCookieName":          {"authGate.holdsPageKey", "authGate.validSession", "authGate.wrap"},
		"holdsPageKey":               {"authGate.boardPageSession", "authGate.godViewAuthorized"},
		"boardPageSession":           {"authGate.wrap"},
		"pageKeyFor":                 {"authGate.wrap"},
		"validSession":               {"browsableWithSession", "authGate.boardPageSession", "authGate.godViewAuthorized"},
		"presenceBootstrap":          {"authGate.wrap"},
		"cliAdminAccess":             {"authGate.serveCLIAdminSession", "authGate.authorizeCLIAdminOperation"},
		"openCLIAdminSession":        {"authGate.serveCLIAdminSession"},
		"serveCLIAdminSession":       {"authGate.wrap"},
		"authorizeCLIAdminOperation": {"authGate.wrap"},
		"confirmCLIAdminStepUp":      {"authGate.authorizeCLIAdminOperation"},
	})
}

func assertHumanAuthorityHelperCallers(t *testing.T, allowed map[string][]string) {
	t.Helper()
	seen := map[string]map[string]bool{}
	fset := token.NewFileSet()
	walk(t, repoRoot(t), func(rel, abs string) {
		if !strings.HasPrefix(rel, "cmd/dibd/") || !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return
		}
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			owner := "package initializer"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				owner = fn.Name.Name
				if fn.Recv != nil {
					typ := fn.Recv.List[0].Type
					if ptr, ok := typ.(*ast.StarExpr); ok {
						typ = ptr.X
					}
					if id, ok := typ.(*ast.Ident); ok {
						owner = id.Name + "." + owner
					}
				}
			}
			direct := map[*ast.SelectorExpr]bool{}
			ast.Inspect(decl, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						direct[sel] = true
					}
				}
				return true
			})
			ast.Inspect(decl, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				callers, tracked := allowed[sel.Sel.Name]
				if !tracked {
					return true
				}
				if !direct[sel] {
					t.Errorf("%s: authority helper method value escapes its classified caller", fset.Position(sel.Pos()))
				}
				classified := false
				for _, caller := range callers {
					classified = classified || caller == owner
				}
				if !classified {
					t.Errorf("%s: unclassified authority helper caller %s -> %s", fset.Position(sel.Pos()), owner, sel.Sel.Name)
				}
				if seen[sel.Sel.Name] == nil {
					seen[sel.Sel.Name] = map[string]bool{}
				}
				seen[sel.Sel.Name][owner] = true
				return true
			})
		}
	})
	for helper, callers := range allowed {
		for _, caller := range callers {
			if !seen[helper][caller] {
				t.Errorf("classified helper edge disappeared: %s -> %s; reclassify the inventory", caller, helper)
			}
		}
	}
}
