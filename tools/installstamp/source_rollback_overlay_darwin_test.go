// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Substitute native identity and external registration, never the actual
// install, candidate check, paired capture, replay or rollback implementation.
func (f *sourceRollbackFixture) installOverlay(t *testing.T) string {
	t.Helper()
	replacements := make(map[string]string)
	add := func(rel, body string) {
		original := filepath.Join(f.clone, rel)
		canonical, err := filepath.EvalSymlinks(original)
		if err != nil {
			t.Fatal(err)
		}
		fixture := filepath.Join(f.root, strings.ReplaceAll(rel, "/", "-"))
		if err := os.WriteFile(fixture, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		replacements[original], replacements[canonical] = fixture, fixture
	}
	read := func(rel string) string {
		body, err := os.ReadFile(filepath.Join(f.clone, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	identity := read("tools/appbundle/identity.go")
	start := strings.Index(identity, "func bundleIdentity(")
	if start < 0 {
		t.Fatal("private app identity substitution has no unique source boundary")
	}
	end := strings.Index(identity[start:], "\n}")
	if end < 0 {
		t.Fatal("private app identity function is incomplete")
	}
	old := identity[start : start+end+2]
	private := `func bundleIdentity(out string) string {
 absolute, err := filepath.Abs(out)
 if err != nil || !strings.HasPrefix(absolute,__ROOT__+string(os.PathSeparator)) {
  panic("fixture app output escaped its private directory")
 }
 return __ID__
}`
	private = strings.NewReplacer("__ROOT__", strconv.Quote(f.root), "__ID__", strconv.Quote(f.id)).Replace(private)
	identity = strings.Replace(identity, old, private, 1)
	identity = strings.Replace(identity, "\t\"crypto/sha256\"\n", "", 1)
	identity = strings.Replace(identity, "import (", "import (\n\t\"os\"\n\t\"strings\"", 1)
	add("tools/appbundle/identity.go", identity)
	service := read("cmd/dibs/appservice.go")
	if strings.Count(service, `"org.agenxy.dibs.daemon"`) != 1 {
		t.Fatal("private service label substitution has no unique source boundary")
	}
	service = strings.Replace(service, `"org.agenxy.dibs.daemon"`, strconv.Quote(f.id+".daemon"), 1)
	add("cmd/dibs/appservice.go", service)
	// The normal root-to-bundle exec still runs. Add a fail-closed readback
	// immediately before it: no production-id image can enter this proof.
	entry := read("cmd/dibd/bundle_exec_darwin.go")
	entry = strings.Replace(entry, "import (", "import (\n\t\"fmt\"\n\t\"strings\"", 1)
	const beforeExec = `paired := filepath.Join(app, "Contents", "MacOS", "dibd")`
	if strings.Count(entry, beforeExec) != 1 {
		t.Fatal("private daemon entry guard has no unique source boundary")
	}
	guard := `metadata, err := os.ReadFile(filepath.Join(app,"Contents","Info.plist"))
 if err != nil { return err }
 if !strings.Contains(string(metadata), "<key>CFBundleIdentifier</key><string>"+__ID__+"</string>") {
  return fmt.Errorf("refused a non-fixture native bundle before execution")
 }
 service, err := os.ReadFile(filepath.Join(app,"Contents","Library","LaunchAgents",__ID__+".daemon.plist"))
 if err != nil { return err }
 if !strings.Contains(string(service), "<key>Label</key><string>"+__ID__+".daemon</string>") {
  return fmt.Errorf("refused a non-fixture service label before execution")
 }
 ` + beforeExec
	entry = strings.Replace(entry, beforeExec, strings.ReplaceAll(guard, "__ID__", strconv.Quote(f.id)), 1)
	add("cmd/dibd/bundle_exec_darwin.go", entry)
	control := strings.NewReplacer("__DEST__", strconv.Quote(f.dest), "__HOME__", strconv.Quote(f.home),
		"__BOARD__", strconv.Quote(f.board), "__URL__", strconv.Quote(f.server.URL),
		"__KEY__", strconv.Quote(f.secret)).Replace(sourceRollbackServiceOverlay)
	add("cmd/dibs/appservice_command.go", control)
	registrar := `package main
import("fmt";"os";"path/filepath";"strings")
func registerInstalledBundle(app string) error {
 if app != __APP__ { return fmt.Errorf("fixture registrar path escaped") }
 body, err := os.ReadFile(filepath.Join(app,"Contents","Info.plist")); if err != nil { return err }
 if !strings.Contains(string(body),"<key>CFBundleIdentifier</key><string>"+__ID__+"</string>") {
  return fmt.Errorf("refused to register production identity in fixture")
 }
 return nil
}
`
	registrar = strings.NewReplacer("__APP__", strconv.Quote(filepath.Join(f.dest, "Dibs.app")),
		"__ID__", strconv.Quote(f.id)).Replace(registrar)
	add("tools/appbundle/register.go", registrar)
	body, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.root, "rollback-overlay.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return strconv.Quote("-overlay=" + path)
}

const sourceRollbackServiceOverlay = `package main
import("fmt";"os";"os/exec";"path/filepath";"strings";"net/http";"io";"time")
func init() {
 readAppServiceJob = func() ([]byte,error) { return nil,errAppServiceNotLoaded }
 runAppLaunchctl = func(...string) ([]byte,error) { return nil,fmt.Errorf("unfaked native supervisor forbidden") }
 appServiceDiagnostic = func(*exec.Cmd) ([]byte,error) { return nil,fmt.Errorf("unfaked native diagnostic forbidden") }
}
var executeAppServiceCommand = func(cmd *exec.Cmd) ([]byte,error) {
 if os.Getenv("HOME")!=__HOME__ || os.Getenv("DIBS_DIR")!=__BOARD__ ||
    cmd.Path!=filepath.Join(__DEST__,"Dibs.app","Contents","MacOS","dibs-notify") || len(cmd.Args)!=2 {
  return nil,fmt.Errorf("private service boundary escaped its profile")
 }
 mode := strings.TrimPrefix(cmd.Args[1],"--service-")
 if mode!="status" && mode!="register" && mode!="unregister" {return nil,fmt.Errorf("unexpected service mode %s",mode)}
 request,err:=http.NewRequest(http.MethodPost,__URL__+"/"+mode,nil);if err!=nil{return nil,err}
 request.Header.Set("X-Fixture-Key",__KEY__)
 response,err:=(&http.Client{Timeout:20*time.Second}).Do(request);if err!=nil{return nil,err}
 defer response.Body.Close()
 body,err:=io.ReadAll(io.LimitReader(response.Body,65537));if err!=nil{return nil,err}
 if response.StatusCode!=200 || len(body)>65536{return nil,fmt.Errorf("private control refused: %s",body)}
 return body,nil
}
`
