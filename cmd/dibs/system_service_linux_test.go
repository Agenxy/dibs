// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

// Enter through the shipped CLI, not a renderer called only by the test. The
// uncreated tree also catches a print command accidentally becoming an installer.
func TestLinuxSystemServiceRealCLIPrintOnly(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "dibs")
	buildCLIFixture(t, binary, ".")
	workspace := filepath.Join(root, "uncreated")
	home := filepath.Join(workspace, "home")
	board := filepath.Join(workspace, "board 'quoted' & <kept> %n $HOME")
	program := filepath.Join(workspace, "programs", "dibd")
	for _, protected := range []bool{false, true} {
		args := []string{
			"configure", "--system-service", "--user", "board_svc", "--group", "board_svc",
			"--home", home, "--dir", board, "--program", program, "--log-dir", filepath.Join(workspace, "logs"),
		}
		if protected {
			args = append(args, "--require-incident-floor")
		}
		stdout, stderr, err := runLinuxSystemPlan(t, binary, workspace, args)
		if err != nil {
			t.Fatalf("print plan: %v: %s", err, stderr)
		}
		checkLinuxDaemonUnit(t, stdout, program, home, board, protected)
		for _, want := range []string{
			"Nothing was installed", "systemctl --system", "daemon-reload", "enable --now",
			"disable --now", "is-active", "serving-build.json", "0700", "no login", "root-controlled",
			"incident-floors", "missing", "journalctl", "boot", "rollback",
		} {
			if !strings.Contains(stderr, want) {
				t.Errorf("admin procedure omitted %q: %s", want, stderr)
			}
		}
		if strings.Contains(stdout+stderr, "launchctl") {
			t.Error("Linux plan still describes launchd")
		}
		if _, err := os.Lstat(workspace); !os.IsNotExist(err) {
			t.Fatalf("print command touched uncreated workspace: %v", err)
		}
	}
}

func checkLinuxDaemonUnit(t *testing.T, unit, program, home, board string, protected bool) {
	t.Helper()
	for _, want := range []string{
		"[Unit]", "[Service]", "Type=exec", "User=board_svc", "Group=board_svc",
		"UMask=0077", "Restart=on-failure", "RestartSec=", "StartLimitIntervalSec=", "StartLimitBurst=",
		"NoNewPrivileges=yes", "ProtectSystem=strict", "ProtectHome=tmpfs", "PrivateTmp=yes",
		"CapabilityBoundingSet=", "AmbientCapabilities=", "StandardOutput=journal", "StandardError=journal",
		"WantedBy=multi-user.target", "Environment=" + systemdPath("HOME="+home),
		"ExecStart=" + systemdArg(program) + " " + systemdArg("-dir") + " " + systemdArg(board),
		"ReadWritePaths=" + systemdPath(board), "BindPaths=" + systemdPath(filepath.Join(home, ".dibs-run")),
		"ReadWritePaths=" + systemdPath(boardbackup.UpgradeStore(board)),
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("system unit omitted %q: %s", want, unit)
		}
	}
	wantFlags := 0
	if protected {
		wantFlags = 1
	}
	if n := strings.Count(unit, "-require-incident-floor"); n != wantFlags {
		t.Errorf("protected startup flag count = %d, want %d", n, wantFlags)
	}
	if strings.Contains(unit, "sudo") || strings.Contains(unit, "<?xml") || strings.Contains(unit, "ReadWritePaths=/\n") {
		t.Error("stdout must be only a narrowly sandboxed systemd unit")
	}
}

// Path directives do not expand environment variables, unlike ExecStart.
// Keep this independent of the production quoting helper: using systemdArg for
// these paths would silently double a literal dollar in the sandbox boundary.
func systemdPath(path string) string {
	path = strings.ReplaceAll(path, `\`, `\\`)
	path = strings.ReplaceAll(path, `"`, `\"`)
	return `"` + strings.ReplaceAll(path, "%", "%%") + `"`
}

func runLinuxSystemPlan(t *testing.T, binary, workspace string, args []string) (string, string, error) {
	t.Helper()
	cmd := procexec.Command(t.Context(), binary, args...)
	cmd.Env = diagnosticFixtureEnv(filepath.Join(workspace, "caller-home"), filepath.Join(workspace, "other-board"), "127.0.0.1:1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	prepare := procexec.Command(t.Context(), binary, "--help")
	prepare.Env = cmd.Env
	testexec.PrepareExecutable(t, prepare)
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}
