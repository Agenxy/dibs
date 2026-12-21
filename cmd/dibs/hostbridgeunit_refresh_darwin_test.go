// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBridgeServiceRefreshPreservesRecordedIdentityAndHandEdits(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "client")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_ADDR", "https://127.0.0.1:49779")
	t.Setenv(boardPeerEnv, "")
	t.Setenv("DIBS_HOST_ID", "")
	if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte(strings.Repeat("a", 64)), 0o600); err != nil {
		t.Fatal(err)
	}
	config := "[wake.exec.codex]\nargv = [\"codex\",\"queue\",\"--thread\",\"{thread}\",\"--message\",\"{message}\"]\n"
	if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	const oldBinary = "/opt/recorded-dibs/bin/dibs"
	env := map[string]string{"DIBS_ADDR": "https://127.0.0.1:49778", "DIBS_DIR": dir, "DIBS_TRANSPORT": "https", "PATH": "/recorded/path"}
	target, legacy, _, err := bridgeUnit("darwin", oldBinary, dir, env)
	if err != nil {
		t.Fatal(err)
	}
	// Exact pre-fix generated image: pinned identity/environment, launchd-opened
	// log paths, no umask. This fixture enters through the production command.
	legacy = strings.ReplaceAll(legacy, "  <key>Umask</key><integer>63</integer>\n", "")
	for _, key := range []string{"StandardOutPath", "StandardErrorPath"} {
		legacy = strings.Replace(legacy, "<key>"+key+"</key><string>/dev/null</string>",
			"<key>"+key+"</key><string>"+xmlText(filepath.Join(dir, "host-bridge.log"))+"</string>", 1)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o644); err != nil {
		t.Fatal(err)
	}
	const grant = "everyone allow write"
	if out, err := exec.Command("/bin/chmod", "+a", grant, target).CombinedOutput(); err != nil {
		t.Fatalf("setup: add actual fixture write ACL: %v %s", err, out)
	}
	if err := hostBridgeUnit(); err == nil || !strings.Contains(err.Error(), "ACL") {
		t.Fatal("generated-looking unit with another account's write authority was accepted:", err)
	}
	listing, err := exec.Command("/bin/ls", "-le", target).CombinedOutput()
	if err != nil || !strings.Contains(string(listing), grant) {
		t.Fatal("refusal stripped the ACL")
	}
	if out, err := exec.Command("/bin/chmod", "-a", grant, target).CombinedOutput(); err != nil {
		t.Fatalf("setup: remove only our fixture grant: %v %s", err, out)
	}
	if err := hostBridgeUnit(); err != nil {
		t.Fatal("normal command cannot refresh generated old unit:", err)
	}
	current, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	for _, stated := range []string{oldBinary, env["DIBS_ADDR"], env["DIBS_DIR"], env["PATH"], "DIBS_SERVICE_LOG", "<integer>63</integer>"} {
		if !bytes.Contains(current, []byte(stated)) {
			t.Fatalf("refresh lost recorded identity or safe logging %q", stated)
		}
	}
	if bytes.Contains(current, []byte("49779")) {
		t.Fatal("refresh retargeted the recorded board")
	}
	old, err := os.ReadFile(target + ".replaced")
	if err != nil || string(old) != legacy {
		t.Fatal("old unit was not preserved")
	}
	info, err := os.Stat(target)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("new unit is not private")
	}
	out, err := captureStdout(t, hostBridgeUnit)
	if err != nil || !strings.Contains(out, "nothing changed") {
		t.Fatalf("rerun not idempotent: %v %s", err, out)
	}
	after, err := os.Stat(target)
	if err != nil || !os.SameFile(info, after) {
		t.Fatal("current unit was republished")
	}
	edited := bytes.Clone(current)
	edited = append(edited, []byte("\n<!-- operator-owned edit -->\n")...)
	if err := os.WriteFile(target, edited, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := hostBridgeUnit(); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatal("hand edit not refused:", err)
	}
	saved, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(saved, edited) {
		t.Fatal("hand edit overwritten")
	}
}
