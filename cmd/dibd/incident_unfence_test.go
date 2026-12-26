// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestProtectedUnfenceRefusesThroughDaemonCommand(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("protected startup requires private Unix directory enforcement")
	}
	for _, variant := range []string{"outside-record", "ledger-mark-only", "snapshot-mark-only"} {
		t.Run(variant, func(t *testing.T) {
			home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
			bootIncidentFixture(t, home, dir, "", "-require-incident-floor")
			writeFixtureFence(t, dir)
			if variant == "snapshot-mark-only" {
				compactProtectedFixture(t, dir)
			}
			if variant != "outside-record" {
				files, err := filepath.Glob(filepath.Join(home, ".dibs-run", "incident-floors", "*.json"))
				if err != nil || len(files) != 1 {
					t.Fatalf("outside fixture record missing: %v, %v", files, err)
				}
				if err := os.Remove(files[0]); err != nil {
					t.Fatal(err)
				}
			}
			before := fixtureBoardBytes(t, dir)
			for _, extra := range [][]string{nil, {"-require-incident-floor"}} {
				out, err := runFixtureUnfence(t, home, dir, extra...)
				if err == nil || !strings.Contains(out, "signed custodian recovery") {
					t.Fatalf("protected unfence did not refuse: %v, %q", err, out)
				}
				if !maps.Equal(before, fixtureBoardBytes(t, dir)) {
					t.Fatal("refused unfence changed the fenced board")
				}
			}
		})
	}
}

func TestLegacyUnfenceStillWorksThroughDaemonCommand(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("fixture uses Unix directory enforcement")
	}
	home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	bootIncidentFixture(t, home, dir, "")
	writeFixtureFence(t, dir)
	if out, err := runFixtureUnfence(t, home, dir); err != nil || !strings.Contains(out, "Cleared the hub fence") {
		t.Fatalf("legacy unfence did not succeed: %v, %q", err, out)
	}
	if fence, err := paths.ReadBoardFence(dir); err != nil || fence != nil {
		t.Fatalf("legacy fence was not cleared: %+v, %v", fence, err)
	}
}

func TestUnfenceRefusesUnreadableIncidentEvidence(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("fixture uses Unix directory enforcement")
	}
	home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	bootIncidentFixture(t, home, dir, "")
	writeFixtureFence(t, dir)
	if err := os.Remove(filepath.Join(dir, "key")); err != nil {
		t.Fatal(err)
	}
	before := fixtureBoardBytes(t, dir)
	if _, err := runFixtureUnfence(t, home, dir); err == nil {
		t.Fatal("unfence continued without verifiable board evidence")
	}
	if !maps.Equal(before, fixtureBoardBytes(t, dir)) {
		t.Fatal("refused unfence changed the fenced board")
	}
}

func writeFixtureFence(t *testing.T, dir string) {
	t.Helper()
	if err := paths.WriteBoardFence(dir, paths.BoardFence{
		NodeID: "promoted-fixture", KeyPin: "fixture-pin", BoardURL: "https://fixture.invalid", Serial: 1,
	}); err != nil {
		t.Fatal(err)
	}
}

func runFixtureUnfence(t *testing.T, home, dir string, extra ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestProtectedStartupUsesDaemonEntryPoint$")
	args := append([]string{"dibd", "-dir", dir, "-unfence"}, extra...)
	cmd.Env = append(nativeProbeEnv(home, "", ""), "GORACE=atexit_sleep_ms=0",
		"DIBS_MACHINE_ID=incident-daemon-test", "DIBS_TEST_INCIDENT_DAEMON=1",
		"DIBS_TEST_INCIDENT_ARGS="+strings.Join(args, "\n"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func compactProtectedFixture(t *testing.T, dir string) {
	t.Helper()
	node, err := os.ReadFile(filepath.Join(dir, "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), string(node), box)
	if err != nil {
		t.Fatal(err)
	}
	log.KeepHistory(time.Nanosecond)
	state := core.NewState(string(node), core.DefaultLimits())
	_, err = log.Replay(state)
	if err = errors.Join(err, log.Close()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, "ledger.jsonl")); err != nil || info.Size() != 0 {
		t.Fatalf("incident mark was not compacted into the snapshot: %v, %v", info, err)
	}
}

func fixtureBoardBytes(t *testing.T, dir string) map[string][sha256.Size]byte {
	t.Helper()
	files := map[string][sha256.Size]byte{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err == nil {
			files[path] = sha256.Sum256(raw)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
