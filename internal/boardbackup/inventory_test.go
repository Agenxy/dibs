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
	"regexp"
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
	got, err := InspectInventory(dir)
	if err != nil || got.Unknown != 1 || !reflect.DeepEqual(got.Sample, []string{"unknown-credential"}) {
		t.Fatalf("inventory: %v %v", got, err)
	}
}

func TestOperatorPlistArtifactsDoNotReclassifyPrivateMaterial(t *testing.T) {
	for _, name := range []string{"org.agenxy.dibs.plist.backup", "org.agenxy.dibs-bridge-abc.plist.bak"} {
		if !IsOperatorArtifact(name) {
			t.Fatal("operator plist artifact not shared with audit", name)
		}
	}
	for _, name := range []string{
		"org.agenxy.dibs.plist", "org.agenxy.dibs-other.plist.backup", "harness-session-nonces-v1.json",
		"host.credential", "dibd-manual.log", "backup.log", "dibs.toml.bak-previous", ".nonces-12345", "backup.age",
	} {
		if IsOperatorArtifact(name) {
			t.Fatal("private material became an operator warning", name)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "org.agenxy.dibs.plist.backup"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	inventory, err := InspectInventory(dir)
	if err != nil || inventory.Operator != 1 || inventory.Unknown != 0 {
		t.Fatal("backup and audit inventory disagree about operator artifact", inventory, err)
	}
}

func TestBackupInventorySeparatesRollbackFromPrivateExclusions(t *testing.T) {
	for _, name := range []string{"rollback", "rollback-0.0.40", ".rollback-1"} {
		if !IsSoftwareRollback(name) {
			t.Errorf("software rollback is not classified: %s", name)
		}
	}
	for _, name := range []string{"out", "host.credential", "acme-cache", "backup.log", ".backup-work", "private-unknown"} {
		if IsSoftwareRollback(name) {
			t.Errorf("private or unknown entry mistaken for software rollback: %s", name)
		}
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
	checkNotifierLockWriter(t, repo)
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
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := boardPathName(call, path)
		if name == "" || name == "." || name == ".." {
			return true
		}
		*checked++
		if _, ok := classification(name); !ok {
			t.Errorf("%s writes or reads a board path with no backup classification: %q", set.Position(call.Pos()), name)
		}
		return true
	})
	return nil
}

func boardPathName(call *ast.CallExpr, path string) string {
	if len(call.Args) >= 2 && selectorIs(call.Fun, "filepath", "Join") && dataDirectoryExpression(call.Args[0], path) {
		return stringLiteral(call.Args[1])
	}
	switch filepath.Base(path) {
	case "client_drift.go":
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "publishBoardDrift" {
			return stringLiteral(call.Args[3]) + "-notice.json"
		}
	case "admin_presence.go":
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "publishProfileFile" {
			return stringLiteral(call.Args[1])
		}
	case "receipt.go":
		if selectorIs(call.Fun, "os", "MkdirTemp") {
			return strings.ReplaceAll(stringLiteral(call.Args[1]), "*", "123")
		}
	case "record.go":
		if selectorIs(call.Fun, "root", "Rename") {
			return stringLiteral(call.Args[1])
		}
	}
	return ""
}

func checkNotifierLockWriter(t *testing.T, repo string) {
	t.Helper()
	path := filepath.Join(repo, "internal", "notify", "app", "notify_darwin.swift")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := regexp.MustCompile(`"\/\.dibs\/([^"/]+)"`)
	matches := writer.FindAllSubmatch(source, -1)
	if len(matches) == 0 {
		t.Fatal("could not locate the notifier's home-directory writer")
	}
	for _, match := range matches {
		if _, ok := classification(string(match[1])); !ok {
			t.Errorf("native notifier writes an unclassified path: %q", match[1])
		}
	}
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
	if id, ok := expr.(*ast.Ident); ok && id.Obj != nil && id.Obj.Kind == ast.Con {
		if spec, ok := id.Obj.Decl.(*ast.ValueSpec); ok {
			for i, name := range spec.Names {
				if name == id && i < len(spec.Values) {
					return stringLiteral(spec.Values[i])
				}
				if name.Name == id.Name && i < len(spec.Values) {
					return stringLiteral(spec.Values[i])
				}
			}
		}
	}
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	name, _ := strconv.Unquote(literal.Value)
	return name
}
