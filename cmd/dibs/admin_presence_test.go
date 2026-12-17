// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestRoleGrantReadsAsEnglish(t *testing.T) {
	for role, want := range map[string]string{"admin": "an", "coordinator": "a", "member": "a"} {
		if got := article(role); got != want {
			t.Errorf("article(%q) = %q, want %q", role, got, want)
		}
	}
}

// Real host commands make independent daemon clients. The second command must
// present the first confirmation without opening another sheet.
func TestHostCommandsReuseCLIAdminSession(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("CLI sessions use owner-authenticated local IPC")
	}
	dir := cliIPCProfile(t)
	t.Setenv("DIBS_DIR", dir)
	t.Setenv("DIBS_TRANSPORT", "local")
	t.Setenv("DIBS_ADMIN", "1")
	if err := os.WriteFile(filepath.Join(dir, "local.secret"), []byte("fixture-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	previousTTY, previousAvailability, previousArgs := adminTerminal, adminPresenceAvailable, os.Args
	adminTerminal = func() bool { return true }
	adminPresenceAvailable = func() bool { return true }
	t.Cleanup(func() {
		adminTerminal, adminPresenceAvailable, os.Args = previousTTY, previousAvailability, previousArgs
	})

	token := strings.Repeat("3b", 32)
	var requests, prompts, stepUps atomic.Int32
	var promptName atomic.Value
	srv := newLocalTestServer(t, dir, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/cli-admin/session":
			prompts.Add(1)
			promptName.Store(r.Header.Get("X-Dibs-CLI-Command"))
			_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
		// Support the old UI contract too, so the regression fails because it
		// prompts twice, even though both original admin commands worked.
		case "POST /bootstrap":
			prompts.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]string{"bt": "old"})
		case "GET /":
			http.SetCookie(w, &http.Cookie{Name: "dibs_session", Value: "old"})
			w.Header().Set("Location", "/#k=old-key")
			w.WriteHeader(http.StatusSeeOther)
		case "HEAD /api/cli-admin/session":
			if r.Header.Get("X-Dibs-CLI-Admin") != token {
				http.Error(w, "missing cached credential", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/admin/host-credentials":
			if r.Header.Get("X-Dibs-CLI-Admin") != token && r.Header.Get("X-Dibs-Board-Key") != "old-key" {
				http.Error(w, "missing admin credential", http.StatusUnauthorized)
				return
			}
			requests.Add(1)
			_, _ = w.Write([]byte("{}"))
		case "POST /api/admin/desktop-approvals":
			if r.Header.Get("X-Dibs-CLI-Step-Up") != "1" || r.Header.Get("X-Dibs-Presence-Code") == "" ||
				r.Header.Get("X-Dibs-CLI-Admin") != "" {
				http.Error(w, "desktop approvals off needs its own confirmation", http.StatusForbidden)
				return
			}
			stepUps.Add(1)
			_, _ = w.Write([]byte(`{"setting":"human.confirm_privileged_desktop","value":"false"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Setenv("DIBS_ADDR", srv.URL)
	for _, args := range [][]string{{"add", "MacMini", "--host-id", "fixture-id"}, {"list"}} {
		os.Args = append([]string{"dibs", "host"}, args...)
		if err := hostCmd(args); err != nil {
			t.Fatalf("host %s: %v", args[0], err)
		}
	}
	if requests.Load() != 2 || prompts.Load() != 1 {
		t.Fatalf("two authorized commands must use one confirmation, got %d commands and %d prompts",
			requests.Load(), prompts.Load())
	}
	if name, _ := promptName.Load().(string); name != "dibs host add MacMini" {
		t.Fatalf("confirmation described %q", name)
	}
	info, err := os.Lstat(filepath.Join(dir, "cli-admin.session"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("session file must be private: %v, %v", info, err)
	}
	os.Args = []string{"dibs", "desktop-approvals", "off"}
	t.Setenv("DIBS_TOKEN", "")
	if err := desktopApprovalsCmd([]string{"off"}); err != nil {
		t.Fatalf("desktop approvals off with a live session: %v", err)
	}
	if stepUps.Load() != 1 || prompts.Load() != 1 {
		t.Fatal("protected command did not ask afresh without opening a reusable session")
	}
	adminTerminal = func() bool { return false }
	if err := desktopApprovalsCmd([]string{"off"}); err == nil || stepUps.Load() != 1 {
		t.Fatal("unattended command used the live session to disable desktop confirmation")
	}
}

func TestCodexHooksTrustUsesOnlyCodex(t *testing.T) {
	home := t.TempDir()
	binary := filepath.Join(t.TempDir(), "codex")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if out, err := procexec.Command(t.Context(), "go", "build", "-o", binary, "./testdata/codexplugin").CombinedOutput(); err != nil {
		t.Fatalf("build Codex fixture: %v %s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--version"))
	t.Setenv("CODEX_HOME", home)
	t.Setenv("DIBS_TEST_APPROVAL_REFRESH", "1")
	plugin := filepath.Join(home, "plugins", "cache", "dibs", "dibs", "fixture-v1")
	if err := os.MkdirAll(plugin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "hooks.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DIBS_ADMIN", "1")
	t.Setenv("DIBS_DIR", filepath.Join(home, "absent-board"))
	oldBinary := codexBinary
	codexBinary = func() string { return binary }
	t.Cleanup(func() { codexBinary = oldBinary })
	runTrust := func() string {
		t.Helper()
		out, err := captureStdout(t, func() error { return codexHooksCmd([]string{"--trust"}) })
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const restart = "Restart ChatGPT to reload Dibs hooks."
	if out := runTrust(); !strings.Contains(out, restart) {
		t.Fatalf("the trust command omitted the recovery action: %q", out)
	}
	if _, err := os.Stat(filepath.Join(home, "fixture-hook-approval.json")); err != nil {
		t.Fatalf("hook approval did not reach the Codex app-server: %v", err)
	}
	out := runTrust()
	if !strings.Contains(out, "all 1 approved and on in the saved Codex configuration") || strings.Contains(out, "trusted 1 hook(s)") {
		t.Fatalf("rechecking the unchanged bundle should report existing approval: %q", out)
	}
	if strings.Contains(out, restart) {
		t.Fatalf("rechecking the unchanged bundle advised a restart: %q", out)
	}
}
