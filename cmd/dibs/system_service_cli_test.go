// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestSystemServiceRealCLIPrintsXMLAndAdminPlanWithoutEffects(t *testing.T) {
	if runtime.GOOS == "linux" {
		t.Skip("native Linux CLI is covered by TestLinuxSystemServiceRealCLIPrintOnly; frozen XML renderer remains covered on every Unix host")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "dibs")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	buildCLIFixture(t, binary, ".")
	workspace := filepath.Join(root, "uncreated")
	for _, backup := range []bool{false, true} {
		verb := []string{"configure"}
		program := "dibd"
		if backup {
			verb, program = []string{"backup", "schedule"}, "dibs"
		}
		args := append(append([]string{}, verb...), "--system-service", "--user", "board_svc", "--group", "board_svc",
			"--home", filepath.Join(workspace, "home"), "--dir", filepath.Join(workspace, "board 'quoted' & <kept>"),
			"--program", filepath.Join(workspace, "programs", program), "--log-dir", filepath.Join(workspace, "logs"))
		cmd := procexec.Command(t.Context(), binary, args...)
		cmd.Env = diagnosticFixtureEnv(filepath.Join(workspace, "client-home"), filepath.Join(workspace, "unrelated-board"), "127.0.0.1:1")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		prepare := procexec.Command(t.Context(), binary, "--help")
		prepare.Env = cmd.Env
		testexec.PrepareExecutable(t, prepare)
		if err := cmd.Run(); err != nil {
			t.Fatal(err, stderr.String())
		}
		if _, err := readPolicyPlist(stdout.Bytes()); err != nil || strings.Contains(stdout.String(), "sudo") {
			t.Fatal("stdout was not only XML:", err, stdout.String())
		}
		for _, want := range []string{"Nothing was checked on this computer", "launchctl bootstrap system", "launchctl bootout system/", "serving-build.json", "sudo /usr/bin/install -o root"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("admin plan omitted %q: %s", want, stderr.String())
			}
		}
		for _, want := range []string{"/bin/test ! -e", "/bin/test ! -L", "Verify absent after stop: /bin/launchctl print system/", "NOT proof of absence"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("printed procedure omitted an explicit precondition: %q", want)
			}
		}
		label := systemServiceLabel
		if backup {
			label = systemBackupLabel
		}
		file := label + ".plist"
		target := filepath.Join("/Library/LaunchDaemons", file)
		for _, want := range []string{
			"owner root, group board_svc, mode 0750",
			"/bin/launchctl print-disabled system",
			"/usr/bin/shasum -a 256 " + shellArg(file) + " " + shellArg(target),
			"/usr/bin/cmp -s " + shellArg(file) + " " + shellArg(target),
		} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("installer procedure omitted %q", want)
			}
		}
		if !backup {
			board := filepath.Join(workspace, "board 'quoted' & <kept>")
			store := shellArg(boardbackup.UpgradeStore(board))
			account := shellArg("board_svc")
			serviceTest := "sudo -u " + account + " -g " + account + " /bin/test"
			doctor := "sudo -u " + account + " /usr/bin/env HOME=" + shellArg(filepath.Join(workspace, "home")) +
				" DIBS_DIR=" + shellArg(board) + " " + shellArg(filepath.Join(workspace, "programs", "dibs")) + " doctor --json"
			for _, want := range []string{
				"Before bootstrap", shellArg(filepath.Join(board, "dibd.log")), doctor,
				"before bootstrap, including for a new board",
				"On its first start, a new protected board records its initial incident floor",
				"20 MiB", "three older files", "not a hard byte cap", "Fallback and launchd logs are not rotated",
				"sudo /usr/bin/install -d -o " + account + " -g " + account + " -m 0700 " + store,
				"reviewed service UID and GID", "every\n  ancestor are real directories",
				"Run install only if the exact entry is missing.", "A dangling symlink counts as",
				"Require a real directory with the reviewed service UID and GID, mode 0700",
				"Correct every failed check before bootstrap.",
				serviceTest + " -r " + shellArg(workspace), serviceTest + " -x " + shellArg(workspace),
				serviceTest + " '!' -w " + shellArg(workspace), serviceTest + " -d " + store,
				serviceTest + " -x " + store, serviceTest + " -w " + store,
			} {
				if !strings.Contains(stderr.String(), want) {
					t.Errorf("server procedure omitted %q", want)
				}
			}
			inspect := "/bin/ls -ldne " + store
			before, after := strings.Index(stderr.String(), inspect), strings.LastIndex(stderr.String(), inspect)
			install := strings.Index(stderr.String(), "sudo /usr/bin/install -d -o "+account+" -g "+account+" -m 0700 "+store)
			if before < 0 || install <= before || after <= install {
				t.Error("copy-directory setup must inspect the exact sibling before and after install")
			}
			if strings.Contains(stderr.String(), "no built-in size cap") {
				t.Error("printed procedure still denies the daemon's rotation policy")
			}
			stopFirst := strings.Index(stderr.String(), "If the server is not confirmed running")
			readAfter := strings.Index(stderr.String(), "Read startup log AFTER bootout")
			if stopFirst < 0 || readAfter < stopFirst || !strings.Contains(stderr.String()[max(0, stopFirst):max(0, readAfter)], "launchctl bootout system/"+label) {
				t.Error("refused-start procedure did not stop KeepAlive before reading the log")
			}
		}
		if backup && strings.Contains(stderr.String(), "PRE-UPGRADE COPY DIRECTORY") {
			t.Error("daily backup plan included a server-startup prerequisite")
		}
		if _, err := os.Lstat(workspace); !os.IsNotExist(err) {
			t.Fatalf("real print command touched nonexistent workspace: %v", err)
		}
	}
}
