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
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestBackupInventoryNamesOnly(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"node_id", "harness-nonces.json", ".nonces-123", "rollback-1", "unknown-credential", "auth.key", "custodian-state.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("private fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := InspectInventory(dir)
	if err != nil || got.Unknown != 3 ||
		!reflect.DeepEqual(got.Sample, []string{"auth.key", "custodian-state.json", "unknown-credential"}) {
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

// otherDirectories names paths under a variable called dir that is not a board.
// Anything else joined to such a variable must be classified, so a new board
// file cannot reach a release that then refuses to upgrade the board.
var otherDirectories = map[string][]string{
	// Store.dir is the outside incident authority, independent of the board.
	"internal/boardbackup/incident_custody.go": {"custodian-state.json", "custody.lock", ".custody-verify-123", ".custody-checkpoint-123"},
	"internal/incidentfloor/store.go":          {"auth.key"},
	"cmd/dibs/antigravitymigration.go":         {"plugins", "mcp_config.json"},
	"cmd/dibs/antigravitypermissions.go":       {"config.json", "mcp_config.json"},
	"cmd/dibs/codexplugin_files.go":            {"receipt.json", ".receipt-123"},
	"cmd/dibs/monitor.go":                      {"nonce", "token"},
	"cmd/dibs/systemd_install.go":              {"dibd"},
	"cmd/dibs/upgrade_cut.go":                  {"upgrade.lock"},
	"cmd/dibs/upgradefetch.go":                 {".dibs-write-probe-123"},
	// Client profile markers. Beside a ledger they contradict it, so the
	// inventory keeps refusing them there.
	"cmd/dibs/service_senders.go":                   {"service.sender"},
	"internal/paths/service_directory.go":           {"host.auth"},
	"internal/blobstore/blobstore.go":               {".tmp-123"},
	"internal/boardbackup/receiver.go":              {".incoming-backup-123"},
	"internal/boardbackup/rollback.go":              {upgradeManifest},
	"internal/boardbackup/upgrade.go":               {upgradeManifest},
	"internal/harnessenv/claude.go":                 {"*"},
	"internal/harnessenv/claude_desktop_session.go": {"*"},
	"internal/humanauth/presence.go":                {"dibs-presence"},
	"internal/notify/linux.go":                      {"bus"},
	"internal/notify/notify.go":                     {"Dibs.app/Contents/MacOS/dibs-notify"},
	"internal/notify/receipt.go":                    {"receipt"},
	"internal/paths/repoid.go":                      {".git"},
	"internal/selfupdate/fetch.go":                  {"checksums.txt", "checksums.txt.bundle", "production-tuf-cache"},
	"internal/selfupdate/record.go":                 {"checksums.txt", "checksums.txt.bundle", "trusted-root.json", "unused-tuf-cache"},
	"internal/selfupdate/trustroot.go":              {"tuf-repo-cdn.sigstore.dev"},
	"internal/testcodexipc/server.go":               {"ipc.sock"},
	"internal/upgradepayload/payload.go":            {"payload", "old", "dibd", "dibs"},
	"internal/upgradepayload/retained.go":           {"retained-payload.json"},
}

// Scan path construction across Dibs. The runtime inventory covers derived and
// operator names that cannot be resolved from a literal or constant here.
func TestBoardPathWritersHaveBackupClassification(t *testing.T) {
	repo := filepath.Join("..", "..")
	constants := repositoryConstants(t, repo)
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
			return checkBoardPathJoins(t, path, constants, &checked)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	checkNotifierLockWriter(t, repo)
	if checked < 150 {
		t.Fatalf("inventory guard only inspected %d board paths", checked)
	}
}

func checkBoardPathJoins(t *testing.T, path string, constants map[string]string, checked *int) error {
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
		if len(call.Args) >= 2 && dataDirectoryExpression(call.Args[0]) {
			switch {
			case selectorIs(call.Fun, "os", "CreateTemp"), selectorIs(call.Fun, "os", "MkdirTemp"):
				if prefix := stringLiteral(call.Args[1]); prefix != "" {
					name = strings.TrimSuffix(prefix, "*") + "123"
				}
			case name == "" && selectorIs(call.Fun, "filepath", "Join"):
				name = constants[constantKey(call.Args[1], file.Name.Name)]
			}
		}
		if name == "" || name == "." || name == ".." {
			return true
		}
		if slices.Contains(otherDirectories[strings.TrimPrefix(filepath.ToSlash(path), "../../")], name) {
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
	if len(call.Args) >= 2 && selectorIs(call.Fun, "filepath", "Join") && dataDirectoryExpression(call.Args[0]) {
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

func dataDirectoryExpression(expr ast.Expr) bool {
	switch x := expr.(type) {
	case *ast.CallExpr:
		return selectorIs(x.Fun, "paths", "DataDir")
	case *ast.StarExpr:
		id, ok := x.X.(*ast.Ident)
		return ok && id.Name == "dir"
	case *ast.Ident:
		return x.Name == "dir"
	case *ast.SelectorExpr:
		return x.Sel.Name == "dir" || x.Sel.Name == "Dir"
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

// repositoryConstants resolves names declared in another file or package, which
// a single parsed file cannot.
func repositoryConstants(t *testing.T, repo string) map[string]string {
	t.Helper()
	found := map[string]string{}
	for _, tree := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(repo, tree), func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				return err
			}
			for _, decl := range file.Decls {
				group, ok := decl.(*ast.GenDecl)
				if !ok || group.Tok != token.CONST {
					continue
				}
				for _, spec := range group.Specs {
					value := spec.(*ast.ValueSpec)
					for i, name := range value.Names {
						if i < len(value.Values) {
							if text := stringLiteral(value.Values[i]); text != "" {
								found[file.Name.Name+"."+name.Name] = text
							}
						}
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return found
}

func constantKey(expr ast.Expr, pkg string) string {
	switch x := expr.(type) {
	case *ast.Ident:
		return pkg + "." + x.Name
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			return id.Name + "." + x.Sel.Name
		}
	}
	return ""
}
