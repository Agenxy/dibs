// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/upgradepayload"
)

func TestDamagedUpgradeCacheDoesNotHideOtherPreviousPayloads(t *testing.T) {
	home := cliIPCProfile(t)
	board, installed := filepath.Join(home, "board"), filepath.Join(home, "previous")
	for _, dir := range []string{board, installed} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := boardbackup.RecordServingBuild(board, "0.0.16"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		source := "."
		if name == "dibd" {
			source = "../dibd"
		}
		buildCLIFixture(t, filepath.Join(installed, name), source,
			"-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.16")
	}
	if _, err := upgradepayload.RetainInstalled(board, installed); err != nil {
		t.Fatal("setup did not retain a real previous pair:", err)
	}
	cache := boardbackup.UpgradePayloadCache(board)
	cli := filepath.Join(cache, "dibs")
	body, err := os.ReadFile(cli)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cli, append(body, []byte("\nfixture cache damage\n")...), 0o700); err != nil {
		t.Fatal(err)
	}
	if !matchesUpgradePayload(cache, "0.0.16", false) || upgradepayload.CheckRecord(cache) == nil {
		t.Fatal("setup did not damage an otherwise version-matching cache")
	}
	for _, route := range []string{"explicit previous payload", "running binary folder", "no local alternative"} {
		t.Run(route, func(t *testing.T) {
			p := &plan{dir: board}
			running := buildInfo{Version: "0.0.16"}
			want := installed
			switch route {
			case "explicit previous payload":
				p.opts.previousPayload = installed
			case "running binary folder":
				running.BinaryPath = filepath.Join(installed, "dibd")
			case "no local alternative":
				want = ""
			}
			var selected string
			out, err := captureStdout(t, func() error {
				var err error
				// A missing local candidate must leave the signed-release path
				// available; do not fetch from the network in this regression.
				if want == "" {
					selected, err = p.findPreviousPayload(running)
				} else {
					selected, err = p.acquirePreviousPayload(running)
				}
				return err
			})
			if err != nil || selected != want {
				t.Fatalf("damaged cache blocked %s: selected=%q want=%q err=%v", route, selected, want, err)
			}
			if !strings.Contains(out, "damage record") || !strings.Contains(out, "skipping") {
				t.Fatalf("cache damage was not reported while continuing: %s", out)
			}
		})
	}
}
