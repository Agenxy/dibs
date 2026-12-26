// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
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

func TestBoardHomeMaintenanceThroughDaemonCommand(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("real relocation fixture requires Unix host authority")
	}
	t.Run("legacy", func(t *testing.T) {
		dir := privateDaemonFixtureDir(t)
		bootIncidentFixture(t, dir, dir, "")
		writeFixtureFence(t, dir)
		if out, err := runFixtureUnfence(t, dir, dir); err != nil || !strings.Contains(out, "Cleared the hub fence") {
			t.Fatalf("could not unfence board with HOME equal to its directory: %v, %q", err, out)
		}
		marker := prepareBoardHomeRestore(t, dir)
		bootIncidentFixture(t, dir, dir, "", "-relocate")
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("daemon did not finish the verified restore: %v", err)
		}
		bootIncidentFixture(t, dir, dir, "")
	})
	t.Run("protected", func(t *testing.T) {
		dir := privateDaemonFixtureDir(t)
		bootIncidentFixture(t, privateDaemonFixtureDir(t), dir, "", "-require-incident-floor")
		writeFixtureFence(t, dir)
		before := fixtureBoardBytes(t, dir)
		if out, err := runFixtureUnfence(t, dir, dir); err == nil || !strings.Contains(out, "signed custodian recovery") {
			t.Fatalf("protected unfence did not refuse: %v, %q", err, out)
		}
		if !maps.Equal(before, fixtureBoardBytes(t, dir)) {
			t.Fatal("refused unfence changed the protected board")
		}
		// Test relocation independently of the separate promotion fence.
		if err := paths.RemoveBoardFence(dir); err != nil {
			t.Fatal(err)
		}
		prepareBoardHomeRestore(t, dir)
		if err := os.Remove(filepath.Join(dir, "lock")); err != nil {
			t.Fatal(err)
		}
		before = fixtureBoardBytes(t, dir)
		bootIncidentFixture(t, dir, dir, "signed custodian recovery", "-relocate")
		if !maps.Equal(before, fixtureBoardBytes(t, dir)) {
			t.Fatal("refused relocation changed the protected board")
		}
	})
}

func prepareBoardHomeRestore(t *testing.T, dir string) string {
	t.Helper()
	node, err := os.ReadFile(filepath.Join(dir, "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(dir, "ledger.jsonl")
	_, head, err := ledger.Verify(journal)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := ledger.VerifiedSerial(journal)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, boardbackup.RestoreMarker)
	raw, err := json.Marshal(struct {
		State string                 `json:"state"`
		Cut   boardbackup.ReceiptCut `json:"cut"`
	}{"verified", boardbackup.ReceiptCut{Node: string(node), Serial: serial, Head: head}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, machineFile), []byte(strings.Repeat("a", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv(machineid.EnvOverride, "incident-daemon-test")
	// The relocation fixture already knows the destination, independently
	// of the copied board's placement files.
	if err := hostidentity.Bind(string(node), strings.Repeat("b", 64), []string{privateDaemonFixtureDir(t)}); err != nil {
		t.Fatal(err)
	}
	return marker
}

func TestLegacyMaintenanceHandlesAnUncommittedJournalTail(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("real relocation fixture requires Unix host authority")
	}
	home, dir := privateDaemonFixtureDir(t), privateDaemonFixtureDir(t)
	writeLimitBootLedger(t, dir, false)
	bootIncidentFixture(t, home, dir, "")
	journal := filepath.Join(dir, "ledger.jsonl")
	legacy, err := os.ReadFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureFence(t, dir)
	for _, tc := range []struct {
		tail  string
		allow bool
	}{{"{\npartial", false}, {"partial", true}} {
		if err := os.WriteFile(journal, append(legacy, tc.tail...), 0o600); err != nil {
			t.Fatal(err)
		}
		before := fixtureBoardBytes(t, dir)
		out, err := runFixtureUnfence(t, home, dir)
		if tc.allow {
			if err != nil || !strings.Contains(out, "Cleared the hub fence") {
				t.Fatalf("uncommitted tail prevented legacy unfence: %v, %q", err, out)
			}
			if fixtureBoardBytes(t, dir)[journal] != before[journal] {
				t.Fatal("unfence repaired the journal instead of inspecting it")
			}
		} else if err == nil || !strings.Contains(out, "bad JSON") || !maps.Equal(before, fixtureBoardBytes(t, dir)) {
			t.Fatalf("unfence did not leave the damaged journal and fence alone: %v, %q", err, out)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv(machineid.EnvOverride, "incident-daemon-test")
	if err := hostidentity.Bind("limit-boot", strings.Repeat("b", 64), []string{dir}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, machineFile), []byte(strings.Repeat("a", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	bootIncidentFixture(t, home, dir, "", "-relocate")
	if _, _, err := ledger.Verify(journal); err != nil {
		t.Fatalf("relocation did not recover the uncommitted journal tail: %v", err)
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
