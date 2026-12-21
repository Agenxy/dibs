// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestBackupInventoryNamesOnly(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"node_id", "harness-nonces.json", ".nonces-123", "rollback-1", "unknown-credential"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("private fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := UnknownNames(dir)
	if err != nil || !reflect.DeepEqual(got, []string{"unknown-credential"}) {
		t.Fatalf("inventory: %v %v", got, err)
	}
}

func TestFilterNoncesRetainsLiveMailboxAndScopedChoice(t *testing.T) {
	input := `{"dir:v1:x\u0000session:v1:s\u0000choice":"kept","scope:v1:session:v1:s":"use","owner:v1:x":"session:v1:s",
	"dir:v1:y\u0000session:v1:t":"expired","scope:v1:session:v1:t":"old","owner:v1:y":"session:v1:t","legacy":"kept"}`
	got, err := filterNonces(strings.NewReader(input), map[string]bool{"kept": true})
	want := map[string]string{
		"dir:v1:x\x00session:v1:s\x00choice": "kept",
		"scope:v1:session:v1:s":              "use", "owner:v1:x": "session:v1:s", "legacy": "kept",
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered cache did not retain exactly the recoverable credentials: %v", err)
	}
}

// Scan the daemon's board-directory path construction and explicit DataDir
// paths across Dibs. The runtime inventory covers derived and operator names
// that cannot be resolved from a literal or constant at these sites.
func TestBoardPathWritersHaveBackupClassification(t *testing.T) {
	repo := filepath.Join("..", "..")
	checked := 0
	for _, tree := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(repo, tree), func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "testdata" {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			return checkBoardPathJoins(t, path, &checked)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 20 {
		t.Fatalf("inventory guard only inspected %d board paths", checked)
	}
}

func checkBoardPathJoins(t *testing.T, path string, checked *int) error {
	t.Helper()
	set := token.NewFileSet()
	file, err := parser.ParseFile(set, path, nil, 0)
	if err != nil {
		return err
	}
	ast.Inspect(file, func(n ast.Node) bool {
		join, ok := n.(*ast.CallExpr)
		if !ok || len(join.Args) < 2 || !selectorIs(join.Fun, "filepath", "Join") ||
			!dataDirectoryExpression(join.Args[0], path) {
			return true
		}
		name := stringLiteral(join.Args[1])
		if name == "" || name == "." || name == ".." {
			return true
		}
		*checked++
		if _, ok := classification(name); !ok {
			t.Errorf("%s writes or reads a board path with no backup classification: %q", set.Position(join.Pos()), name)
		}
		return true
	})
	return nil
}

func selectorIs(expr ast.Expr, pkg, method string) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != method {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func dataDirectoryExpression(expr ast.Expr, path string) bool {
	switch x := expr.(type) {
	case *ast.CallExpr:
		return selectorIs(x.Fun, "paths", "DataDir")
	case *ast.StarExpr:
		id, ok := x.X.(*ast.Ident)
		return ok && id.Name == "dir" && filepath.Base(filepath.Dir(path)) == "dibd"
	case *ast.Ident:
		return x.Name == "dir" && filepath.Base(filepath.Dir(path)) == "dibd"
	default:
		return false
	}
}

func stringLiteral(expr ast.Expr) string {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	name, _ := strconv.Unquote(literal.Value)
	return name
}
