// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/upgradepayload"
)

// The normal Taskfile and actual installed CLI execute retention, configure,
// paired capture and confirmed rollback. Only native identity and external
// ServiceManagement/LaunchServices boundaries are substituted. This is not
// production-id, native service registration or TCC acceptance evidence.
func TestTaskInstallStoppedBoardSupportsActualRollback(t *testing.T) {
	taskInstallRollback(t, true)
}

func TestTaskInstallUnregisteredBoardSupportsActualRollback(t *testing.T) {
	taskInstallRollback(t, false)
}

func taskInstallRollback(t *testing.T, registered bool) {
	t.Helper()
	if testing.Short() {
		t.Skip("real source install and confirmed rollback in a private clone")
	}
	f := newSourceRollbackFixture(t)
	previous := f.prepareOldSoftware(t)
	seedStoppedInstallBoard(t, f.board)
	t.Setenv("HOME", f.home)
	f.mu.Lock()
	f.approvalRequired = !registered
	f.mu.Unlock()
	if registered {
		// The other case deliberately has no owner, pin or native record.
		pin, err := paths.ServiceConfigPath()
		if err != nil || !strings.HasPrefix(pin, f.home+string(os.PathSeparator)) {
			t.Fatalf("fixture service pin escaped its private home: %q %v", pin, err)
		}
		if err := paths.WriteServiceDirectory(f.board); err != nil {
			t.Fatal(err)
		}
		owner, err := json.Marshal(map[string]any{"version": 1, "app": filepath.Join(f.dest, "Dibs.app")})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(pin), "service-owner.json"), owner, 0o600); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.registered = true
		f.mu.Unlock()
	} else {
		pin, err := paths.ServiceConfigPath()
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range []string{pin, filepath.Join(filepath.Dir(pin), "service-owner.json")} {
			if _, err := os.Lstat(file); !os.IsNotExist(err) {
				t.Fatalf("unregistered setup already has service state: %s %v", file, err)
			}
		}
	}
	// The clone starts at the source worktree's committed HEAD. This makes the
	// same test usable as an actual baseline proof before the fix is committed.
	var installed string
	if registered {
		installed = f.run(t, "task", "install", "DEST="+f.dest)
	} else {
		out, err := f.command("task", "install", "DEST="+f.dest).CombinedOutput()
		installed = string(out)
		if err == nil || !strings.Contains(installed, "board is not running yet") ||
			!strings.Contains(installed, "starts automatically after approval") || strings.Contains(installed, "upgraded:") {
			t.Fatalf("pending approval did not stop install honestly: %v\n%s", err, installed)
		}
	}
	if err := f.checkPrivateIdentity(); err != nil {
		t.Fatal(err)
	}
	cuts, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(f.board), "cut-*"))
	if err != nil || len(cuts) != 1 {
		t.Fatalf("task install did not publish exactly one paired cut: %v %v", cuts, err)
	}
	cut, err := boardbackup.ReadUpgradeCut(cuts[0])
	if err != nil || !cut.PreviousVerified || cut.Previous != "payload" || cut.PreviousVersion != "0.0.15" {
		t.Fatalf("real task install did not retain verified previous software: %+v %v\nINSTALL:\n%s", cut, err, installed)
	}
	for name, want := range previous {
		body, err := os.ReadFile(filepath.Join(cuts[0], "payload", name))
		if err != nil || sha256.Sum256(body) != want {
			t.Fatalf("retained %s changed before real rollback: %v", name, err)
		}
	}
	f.run(t, "/usr/bin/codesign", "--verify", "--deep", "--strict", filepath.Join(cuts[0], "payload", "Dibs.app"))
	if !registered {
		f.approveAndWait(t)
		afterApproval, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(f.board), "cut-*"))
		if err != nil || len(afterApproval) != 1 || afterApproval[0] != cuts[0] {
			t.Fatalf("automatic approval startup failed to reuse the one verified pair: %v %v", afterApproval, err)
		}
		// #869's remove/configure repair keeps the same build. The first
		// startup has already written every reader requirement: recovery must
		// not depend on a new fence or replace the immutable old pair.
		manifest := filepath.Join(cuts[0], "upgrade-cut.json")
		before, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		cli := filepath.Join(f.dest, "dibs")
		f.run(t, cli, "configure", "--service", "--remove")
		f.run(t, cli, "configure", "--service")
		after, err := os.ReadFile(manifest)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("remove/configure repair changed the immutable pair: %v", err)
		}
		recovered := f.readBoard(t)
		if len(recovered.Agents) != 1 || !recovered.has("before-update") {
			t.Fatalf("same-build service repair lost its board: %+v", recovered)
		}
		afterRepair, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(f.board), "cut-*"))
		if err != nil || len(afterRepair) != 1 || afterRepair[0] != cuts[0] {
			t.Fatalf("same-build repair changed cut count: %v %v", afterRepair, err)
		}
	}
	f.registerNewerAgent(t)
	before := f.readBoard(t)
	if len(before.Agents) != 2 || !before.has("newer-only") {
		t.Fatalf("setup did not add the post-update state: %+v", before)
	}
	cli := filepath.Join(f.dest, "dibs")
	preview := f.run(t, cli, "upgrade", "--rollback", "--rollback-cut="+cuts[0])
	confirmation := regexp.MustCompile(`--confirm-rollback=(cut-[^\s/]+/[a-f0-9]{64})`).FindStringSubmatch(preview)
	if len(confirmation) != 2 {
		t.Fatalf("real rollback did not print a confirmation fence: %s", preview)
	}
	out := f.run(t, cli, "upgrade", "--rollback", "--rollback-cut="+cuts[0], "--confirm-rollback="+confirmation[1])
	if !strings.Contains(out, "Restored build 0.0.15") {
		t.Fatalf("confirmed rollback did not report its restored writer: %s", out)
	}
	for name, want := range previous {
		body, err := os.ReadFile(filepath.Join(f.dest, name))
		if err != nil || sha256.Sum256(body) != want {
			t.Fatalf("actual rollback did not restore old %s bytes: %v", name, err)
		}
	}
	f.run(t, "/usr/bin/codesign", "--verify", "--deep", "--strict", filepath.Join(f.dest, "Dibs.app"))
	after := f.readBoard(t)
	if after.Node != before.Node || len(after.Agents) != 1 || !after.has("before-update") || after.has("newer-only") {
		t.Fatalf("actual restored board differs from its saved generation: before=%+v after=%+v", before, after)
	}
	version := f.run(t, cli, "version")
	if !strings.Contains(version, "dibs 0.0.15") || !strings.Contains(version, "dibd  0.0.15") {
		t.Fatalf("old CLI/serving daemon identity was not restored: %s", version)
	}
	if _, err := os.Stat(filepath.Join(boardbackup.UpgradeRollbackRoot(f.board), "newer-board", "ledger.jsonl")); err != nil {
		t.Fatal("newer board was not quarantined:", err)
	}
}

func (f *sourceRollbackFixture) prepareOldSoftware(t *testing.T) map[string][32]byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(f.clone, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		f.run(t, "go", "build", "-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.15",
			"-o", filepath.Join(f.dest, name), "./cmd/"+name)
	}
	f.run(t, "task", "presence")
	f.run(t, "go", "run", "./tools/appbundle", "-o", filepath.Join(f.dest, "Dibs.app"),
		"-daemon", filepath.Join(f.dest, "dibd"), "-presence", filepath.Join(f.clone, "bin", "dibs-presence"),
		"-version", "0.0.15", "-production-identity", "true")
	if err := f.checkPrivateIdentity(); err != nil {
		t.Fatal("old software identity guard:", err)
	}
	f.run(t, "/usr/bin/codesign", "--verify", "--deep", "--strict", filepath.Join(f.dest, "Dibs.app"))
	if !upgradepayload.Matches(f.dest, "0.0.15", true) {
		cli, cliErr := buildinfo.ReadFile(filepath.Join(f.dest, "dibs"))
		daemon, daemonErr := buildinfo.ReadFile(filepath.Join(f.dest, "dibd"))
		t.Fatalf("setup: old software is not an identifiable paired build: CLI=%+v (%v), daemon=%+v (%v)",
			cli, cliErr, daemon, daemonErr)
	}
	previous := make(map[string][32]byte)
	for _, name := range []string{"dibs", "dibd"} {
		body, err := os.ReadFile(filepath.Join(f.dest, name))
		if err != nil {
			t.Fatal(err)
		}
		previous[name] = sha256.Sum256(body)
	}
	return previous
}

func seedStoppedInstallBoard(t *testing.T, dir string) {
	t.Helper()
	for name, value := range map[string]string{
		"node_id": "source-install-fixture", "local.secret": strings.Repeat("a", 64), "machine": machineid.Fingerprint(),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "source-install-fixture", box)
	if err != nil {
		t.Fatal(err)
	}
	s := core.NewState("source-install-fixture", core.DefaultLimits())
	for _, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "before-update", NewToken: "fixture-old-token", AgentKind: core.KindPersistent, Nonce: "fixture-old-nonce"},
		{Kind: core.OpSetDesktopApprovalSetting, Token: "fixture-old-token", SettingValue: "true", SettingKey: core.DesktopApprovalSettingKey},
	} {
		now := time.Now()
		if _, _, err := s.Apply(op, now); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(s.Serial, now, op); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := boardbackup.RecordServingBuild(dir, "0.0.15"); err != nil {
		t.Fatal(err)
	}
}

type sourceFixtureBoard struct {
	Node   string `json:"node"`
	Agents []struct {
		Name string `json:"name"`
	} `json:"agents"`
}

func (b sourceFixtureBoard) has(name string) bool {
	for _, agent := range b.Agents {
		if agent.Name == name {
			return true
		}
	}
	return false
}

func (f *sourceRollbackFixture) request(t *testing.T, method, path string, body []byte) []byte {
	t.Helper()
	client := &http.Client{Transport: localtransport.RoundTripper(f.board, localtransport.Local,
		&http.Transport{DisableKeepAlives: true}), Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(f.ctx, method, "http://"+f.addr+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	secret, err := os.ReadFile(filepath.Join(f.board, "local.secret"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Dibs-Local", strings.TrimSpace(string(secret)))
	req.Header.Set("MCP-Protocol-Version", "2026-07-28")
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal("actual private board request:", err)
	}
	defer func() { _ = response.Body.Close() }()
	out, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("actual board returned %d: %v %s", response.StatusCode, err, out)
	}
	return out
}

func (f *sourceRollbackFixture) readBoard(t *testing.T) sourceFixtureBoard {
	t.Helper()
	var board sourceFixtureBoard
	if err := json.Unmarshal(f.request(t, http.MethodGet, "/api/board", nil), &board); err != nil {
		t.Fatal(err)
	}
	return board
}

func (f *sourceRollbackFixture) registerNewerAgent(t *testing.T) {
	t.Helper()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"register","arguments":{"name":"newer-only","kind":"ephemeral","harness":"fixture","nonce":"fixture-newer-934-long-private-nonce"}}}`)
	out := f.request(t, http.MethodPost, "/mcp", body)
	var result struct {
		Error  json.RawMessage `json:"error"`
		Result *struct {
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &result); err != nil || len(result.Error) != 0 || result.Result == nil || result.Result.IsError {
		t.Fatalf("setup register did not change the real newer board: %v %s", err, out)
	}
}
