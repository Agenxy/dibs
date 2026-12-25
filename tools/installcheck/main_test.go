// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

// Enter the same executable that task install runs, with a joined host's
// profile rather than a local board. Those files must not be made board data.
func TestInstallcheckCommandScopesInventoryToLocalBoards(t *testing.T) {
	ctx, cancel := testexec.BuildContext(t, time.Minute)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "installcheck")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	build := procexec.Command(ctx, "go", "build", "-o", bin, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build installcheck: %v\n%s", err, out)
	}
	for _, local := range []bool{false, true} {
		name := "joined profile"
		if local {
			name = "local board"
		}
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			dir := filepath.Join(home, "profile")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			files := []string{"host.auth", "joined_board_node_id"}
			if local {
				files = append(files, "ledger.jsonl")
			}
			for _, file := range files {
				if err := os.WriteFile(filepath.Join(dir, file), []byte("fixture"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := procexec.Command(ctx, bin)
			cmd.Env = append(os.Environ(), "HOME="+home, "DIBS_DIR="+dir)
			out, err := cmd.CombinedOutput()
			if !local && err != nil {
				t.Fatalf("joined profile has no local board to copy: %v\n%s", err, out)
			}
			if local && (err == nil || !strings.Contains(string(out), "host.auth") ||
				!strings.Contains(string(out), "joined_board_node_id")) {
				t.Fatalf("local board must still refuse both unclassified files: %v\n%s", err, out)
			}
			for _, file := range files {
				body, err := os.ReadFile(filepath.Join(dir, file))
				if err != nil || string(body) != "fixture" {
					t.Fatalf("read-only check changed %s: %v", file, err)
				}
			}
		})
	}
}
