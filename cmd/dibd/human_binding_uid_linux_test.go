// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/procexec"
)

// The explicit root CI fixture already owns a disposable second user. Hand
// the same cold scratch profile to that account and back, with each start
// executing dibd's normal startup as the actual serving UID.
func qHumanBindingAcrossUIDs(t *testing.T, uid, gid uint32, account, image string) {
	t.Helper()
	home, profile := qShortDir(t), qShortDir(t)
	// The daemon keeps its upgrade copies beside the board, so the serving
	// account must own the folder around the board as well as the board.
	dir := filepath.Join(profile, "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	selected, _, original := seedHumanBindingJournal(t, dir, engine.LegacyServingHumanNonce(), "human:"+account)
	writeQBoardConfig(t, dir)
	originalUID, originalGID := os.Geteuid(), os.Getegid()
	transferHumanFixture(t, home, int(uid), int(gid))    // #nosec G115 -- Linux test targets have 64-bit int.
	transferHumanFixture(t, profile, int(uid), int(gid)) // #nosec G115 -- Linux test targets have 64-bit int.
	credentials := &syscall.SysProcAttr{
		Credential: &syscall.Credential{Uid: uid, Gid: gid, Groups: []uint32{gid}},
	}
	bindHumanFixtureAsUser(t, home, dir, selected, image, credentials)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, image, "-test.run=^TestQDaemonChild$")
	cmd.SysProcAttr = credentials
	addr, stop, _ := qStartBoardProcess(t, cmd, dir, home, "DIBS_NOTIFY=off", "DIBS_MACHINE_ID=binding-move-fixture")
	onDestination := sendBindingFixtureRequest(t, addr)
	stop()

	transferHumanFixture(t, profile, originalUID, originalGID)
	addr, stop, _ = qStartBoardCaptured(t, dir, "DIBS_NOTIFY=off", "DIBS_MACHINE_ID=binding-move-fixture")
	onReturn := sendBindingFixtureRequest(t, addr)
	stop()
	for _, serial := range []uint64{original, onDestination, onReturn} {
		assertReplayedHumanBinding(t, dir, selected, serial)
	}
}

func bindHumanFixtureAsUser(t *testing.T, home, dir, selected, image string, credentials *syscall.SysProcAttr) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	run := func(args ...string) []byte {
		t.Helper()
		cmd := humanBindingFixtureCommand(ctx, image, home, dir, args...)
		cmd.SysProcAttr = credentials
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("stopped binding as the destination user: %v %s", err, out)
		}
		return out
	}
	var preview struct{ Cut string }
	out := run("-preview-human-binding", selected)
	first, _, _ := strings.Cut(string(out), "\n")
	if err := json.Unmarshal([]byte(first), &preview); err != nil || preview.Cut == "" {
		t.Fatalf("destination preview has no cut: %v", err)
	}
	out = run("-bind-human", selected, "-human-binding-cut", preview.Cut)
	if !strings.Contains(string(out), `"ok":true`) {
		t.Fatal("destination bind emitted no success receipt")
	}
}

func transferHumanFixture(t *testing.T, dir string, uid, gid int) {
	t.Helper()
	if err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(path, uid, gid)
	}); err != nil {
		t.Fatal(err)
	}
}
