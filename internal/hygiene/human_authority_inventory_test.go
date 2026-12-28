// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package hygiene

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/hostauth"
)

// Membership is static; whether a condition actually enforces admission is
// not. This guard covers the shapes documented in the inventory and explicitly
// does not claim to discover human authority hidden in arbitrary dispatch code.
func TestHumanAuthorityEntryInventoryMatchesStaticCandidates(t *testing.T) {
	root := repoRoot(t)
	body, err := os.ReadFile(filepath.Join(root, "docs/HUMAN-ANSWER-ISOLATION.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, inventory, found := strings.Cut(string(body), "<!-- human-authority-entry-inventory -->")
	if !found {
		t.Fatal("design has no human-authority entry inventory")
	}
	rows := regexp.MustCompile("(?m)^\\| `([^`]+)` \\| (B1|B2-WIRED|B2|C|FACTORY|OBSERVE|SETUP|COORD|HELPER) \\|")
	documented := map[string]bool{}
	for _, row := range rows.FindAllStringSubmatch(inventory, -1) {
		if row[2] == "B2" {
			t.Errorf("inventory leaves %s without a final B2 classification", row[1])
		}
		if documented[row[1]] {
			t.Errorf("inventory repeats %s", row[1])
		}
		documented[row[1]] = true
	}
	actual := map[string]token.Position{}
	fset := token.NewFileSet()
	walk(t, root, func(rel, abs string) {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return
		}
		f, err := parser.ParseFile(fset, abs, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				if key := humanAuthorityInventoryFunction(rel, fn); key != "" {
					actual[key] = fset.Position(fn.Pos())
				}
			}
		}
		if !strings.HasPrefix(rel, "cmd/dibd/") && !strings.HasPrefix(rel, "internal/web/") {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			var route *ast.BasicLit
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				value, _ := strconv.Unquote(lit.Value)
				for _, verb := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"} {
					if strings.HasPrefix(value, verb+" /") {
						route = lit // includes map-driven route tables, not just HandleFunc calls
					}
				}
			}
			if call, ok := n.(*ast.CallExpr); ok && len(call.Args) > 0 {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "HandleFunc" || sel.Sel.Name == "Handle") {
					if literal, ok := call.Args[0].(*ast.BasicLit); ok {
						route = literal
					} else {
						position := fset.Position(call.Args[0].Pos())
						if pattern := computedHumanAuthorityRoute(t, rel, position, call.Args[0]); pattern != "" {
							actual["route:"+pattern] = position
						}
					}
				}
			}
			if route != nil && route.Kind == token.STRING {
				value, err := strconv.Unquote(route.Value)
				if err != nil {
					t.Fatal(err)
				}
				actual["route:"+value] = fset.Position(route.Pos())
			}
			return true
		})
	})
	for _, anchor := range []string{"engine.Engine.HumanAgent", "mcp.Server.humanUnlock", "route:POST /api/human/answer"} {
		if _, ok := actual[anchor]; !ok {
			t.Errorf("guard did not discover production anchor %s", anchor)
		}
	}
	for key, position := range actual {
		if !documented[key] {
			t.Errorf("%s: inventory omits `%s`", position, key)
		}
	}
	for key := range documented {
		if _, ok := actual[key]; !ok {
			t.Errorf("inventory names removed or undiscovered candidate `%s`", key)
		}
	}
}

// Computed registrations still need an inventory row. The joined-human loop
// is already covered by the literal route-table keys discovered above.
func computedHumanAuthorityRoute(t *testing.T, rel string, pos token.Position, expr ast.Expr) string {
	t.Helper()
	if id, ok := expr.(*ast.Ident); ok && id.Name == "pattern" && rel == "cmd/dibd/humanapi.go" {
		return ""
	}
	if add, ok := expr.(*ast.BinaryExpr); ok && add.Op == token.ADD {
		verb, literal := add.X.(*ast.BasicLit)
		path, selector := add.Y.(*ast.SelectorExpr)
		if literal && selector {
			pkg, ident := path.X.(*ast.Ident)
			if ident {
				switch pkg.Name + "." + path.Sel.Name {
				case "boardbackup.CapturePath":
					if verb.Value == `"POST "` {
						return "POST " + boardbackup.CapturePath
					}
				case "hostauth.IdentityPath":
					if verb.Value == `"GET "` {
						return "GET " + hostauth.IdentityPath
					}
				}
			}
		}
	}
	t.Errorf("%s: classify this computed HTTP route in the human authority inventory", pos)
	return ""
}

func humanAuthorityInventoryFunction(rel string, fn *ast.FuncDecl) string {
	receiver := ""
	if fn.Recv != nil {
		typ := fn.Recv.List[0].Type
		if ptr, ok := typ.(*ast.StarExpr); ok {
			typ = ptr.X
		}
		if id, ok := typ.(*ast.Ident); ok {
			receiver = id.Name + "."
		}
	}
	name := fn.Name.Name
	switch {
	case strings.HasPrefix(rel, "internal/engine/"):
		generic := map[string]bool{
			"New": true, "Do": true, "execWithReceipt": true, "authObserve": true,
			"GrantRole": true, "HostCredentialByAgent": true, "ServiceSendersByAgent": true,
			"commitHostCredential": true, "manageServiceSendersLocked": true,
			"SetQueueOrderLock": true, "Relocate": true, "respondAsHuman": true,
		}
		if (ast.IsExported(name) && strings.Contains(name, "Human")) || generic[name] {
			return "engine." + receiver + name
		}
	case strings.HasPrefix(rel, "cmd/dibd/"):
		if receiver == "humanAPI." || receiver == "nativeHumanAPI." || receiver == "authGate." {
			return "dibd." + receiver + name
		}
	case strings.HasPrefix(rel, "internal/mcp/"):
		if receiver == "Server." && strings.Contains(strings.ToLower(name), "human") {
			return "mcp." + receiver + name
		}
	case strings.HasPrefix(rel, "internal/web/"):
		if receiver == "Server." && (name == "apiAct" || strings.Contains(name, "Human")) {
			return "web." + receiver + name
		}
	case strings.HasPrefix(rel, "internal/invites/"):
		if receiver == "Service." && (name == "Human" || name == "Handle") {
			return "invites." + receiver + name
		}
	}
	return ""
}
