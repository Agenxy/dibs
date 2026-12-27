// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

func TestDirectUpgradeStartCopyFailureNamesTheRetry(t *testing.T) {
	for _, tc := range []struct {
		cause error
		hint  string
	}{
		{syscall.ENOSPC, "free disk space on the board's volume, then start dibd again"},
		{context.DeadlineExceeded, "the copy reached its five-minute limit"},
	} {
		err := startupCutFailure(&os.PathError{Op: "copy", Path: "fixture", Err: tc.cause})
		if !errors.Is(err, tc.cause) || !strings.Contains(err.Error(), tc.hint) ||
			!strings.Contains(err.Error(), "start dibd again") {
			t.Errorf("startup copy failure lost its cause or corrective action: %v", err)
		}
	}
}

// Enter through the candidate's real read-only CLI path. The registry added
// for pre-upgrade copies must also advertise this branch's new retention fence.
func TestUpgradeCheckAdvertisesRetentionBeforeWritingFence(t *testing.T) {
	assertUpgradeCheckAdvertisesFeature(t, core.FeatureRetentionInputs)
}

func TestUpgradeCheckAdvertisesFoldBeforeWritingFence(t *testing.T) {
	assertUpgradeCheckAdvertisesFeature(t, core.FeatureFoldInputs)
}

func TestUpgradeCheckAdvertisesCanonicalBeforeWritingFence(t *testing.T) {
	assertUpgradeCheckAdvertisesFeature(t, core.FeatureCanonicalPreviewCollections)
}

func assertUpgradeCheckAdvertisesFeature(t *testing.T, feature string) {
	t.Helper()
	dir, ledgerPath, before := unfencedUpgradeBoard(t, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestQDaemonChild$")
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""),
		"DIBS_Q_DAEMON_CHILD=1", "DIBS_Q_CHECK=1", "DIBS_DIR="+dir,
		"DIBS_ADDR="+port.Addr, boardbackup.UpgradeCheckEnv+"=1")
	port.Release(t)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("candidate read-only check failed: %v %s", err, out)
	}
	var check boardbackup.UpgradeCheck
	if err := json.NewDecoder(bytes.NewReader(out)).Decode(&check); err != nil {
		t.Fatalf("candidate did not emit its upgrade inventory: %v %s", err, out)
	}
	if check.Cut.Serial != 2 || !slices.Contains(check.Missing, feature) {
		t.Fatalf("candidate did not advertise %s before its first fence: %+v", feature, check)
	}
	after, err := os.ReadFile(ledgerPath)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("read-only upgrade check changed the pre-fence ledger: %v", err)
	}
}

func TestDirectUpgradeStartSavesBeforeStartupReaderFence(t *testing.T) {
	t.Run("contiguous history", func(t *testing.T) { testDirectUpgradeStartCut(t, 1) })
	t.Run("forward serial gap", func(t *testing.T) { testDirectUpgradeStartCut(t, 7) })
}

func testDirectUpgradeStartCut(t *testing.T, firstSerial uint64) {
	t.Helper()
	dir, ledgerPath, before := unfencedUpgradeBoard(t, firstSerial)
	_, stop := qStartBoard(t, dir)
	stop()

	cuts, err := filepath.Glob(filepath.Join(boardbackup.UpgradeStore(dir), "cut-*", "upgrade-cut.json"))
	if err != nil || len(cuts) != 1 {
		t.Fatalf("direct restart did not publish one cut: %v %v", cuts, err)
	}
	var cut boardbackup.UpgradeCut
	body, err := os.ReadFile(cuts[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &cut); err != nil {
		t.Fatal(err)
	}
	saved := cut.Check.Cut
	if cut.PreviousVerified || saved.Serial != firstSerial+1 ||
		!slices.Contains(cut.Check.Missing, core.FeatureDesktopApproval) {
		t.Fatalf("cut did not describe the unfenced previous state: %+v", cut)
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(cuts[0]), "ledger.jsonl"))
	if err != nil || !bytes.Equal(raw, before) {
		t.Fatalf("cut did not retain the pre-fence ledger bytes: %v", err)
	}
	baseline, _, err := boardbackup.ReplayUpgradeCut(filepath.Dir(cuts[0]), saved)
	if err != nil || slices.Contains(baseline.RequiredFeatures, core.FeatureDesktopApproval) {
		t.Fatalf("saved cut was fenced or unreadable: %v", err)
	}
	if firstSerial > 1 {
		if _, _, err := boardbackup.Replay(filepath.Dir(cuts[0]), saved); err == nil ||
			!strings.Contains(err.Error(), "ledger serial gap") {
			t.Fatalf("remote backup verification changed its serial-gap rule: %v", err)
		}
	}
	after, err := os.ReadFile(ledgerPath)
	if err != nil || !bytes.Contains(after, []byte(core.OpRequireV17Features)) {
		t.Fatalf("fixture did not trigger the startup reader fence: %v", err)
	}
}

func TestEmptySystemBoardFirstStartWithReadOnlyParent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write to the fixture's read-only parent")
	}
	for _, tc := range []struct {
		name      string
		protected bool
		prepared  bool
	}{
		{name: "ordinary without sibling"},
		{name: "protected without sibling", protected: true},
		{name: "protected with prepared sibling", protected: true, prepared: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent, err := filepath.EvalSymlinks(privateDaemonFixtureDir(t))
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(parent, "board")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			store := boardbackup.UpgradeStore(dir)
			if tc.prepared {
				if err := os.Mkdir(store, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(parent, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(parent, 0o700); err != nil {
					t.Error(err)
				}
			})
			home := privateDaemonFixtureDir(t)
			switch {
			case !tc.protected:
				bootIncidentFixture(t, home, dir, "")
				if _, err := os.Lstat(store); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("ordinary genesis unexpectedly needed the copy store: %v", err)
				}
			case !tc.prepared:
				bootIncidentFixture(t, home, dir,
					"could not protect this board before writing reader requirements: mkdir "+store+": permission denied",
					"-require-incident-floor")
			default:
				bootIncidentFixture(t, home, dir, "", "-require-incident-floor")
				assertProtectedGenesisCut(t, store)
			}
		})
	}
}

func assertProtectedGenesisCut(t *testing.T, store string) {
	t.Helper()
	cuts, err := filepath.Glob(filepath.Join(store, "cut-*", "upgrade-cut.json"))
	if err != nil || len(cuts) != 1 {
		t.Fatalf("first protected start did not publish one cut: %v %v", cuts, err)
	}
	body, err := os.ReadFile(cuts[0])
	if err != nil {
		t.Fatal(err)
	}
	var cut boardbackup.UpgradeCut
	if err := json.Unmarshal(body, &cut); err != nil {
		t.Fatal(err)
	}
	saved := cut.Check.Cut
	state, _, err := boardbackup.ReplayUpgradeCut(filepath.Dir(cuts[0]), saved)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Serial != 1 || state.IncidentFloor == nil || len(cut.Check.Missing) == 0 {
		t.Fatalf("copy did not preserve the genesis floor before the reader fence: %+v", cut.Check)
	}
}

func TestDirectUpgradeStartRefusesBeforeAppendingWhenCutFails(t *testing.T) {
	dir, ledgerPath, before := unfencedUpgradeBoard(t, 1)
	if err := os.WriteFile(filepath.Join(dir, "unclassified-test-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestQDaemonChild$")
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""),
		"DIBS_Q_DAEMON_CHILD=1", "DIBS_DIR="+dir, "DIBS_ADDR="+port.Addr)
	port.Release(t)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil || err == nil || !strings.Contains(string(out), "unclassified upgrade state") {
		t.Fatalf("startup did not refuse the failed cut: %v %s", err, out)
	}
	after, err := os.ReadFile(ledgerPath)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("failed cut changed the ledger: %v", err)
	}
}

func unfencedUpgradeBoard(t *testing.T, firstSerial uint64) (string, string, []byte) {
	t.Helper()
	dir := filepath.Join(qShortDir(t), "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const node = "cut-test"
	for name, value := range map[string]string{"node_id": node, "local.secret": qFixtureSecret} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "ledger.jsonl")
	led, err := ledger.Open(path, node, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })
	state := core.NewState(node, core.DefaultLimits())
	now := time.Now().UTC()
	for offset, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "cut-fixture-agent", NewToken: "fixture-token"},
		{
			Kind: core.OpSetDesktopApprovalSetting, Token: "fixture-token", SettingValue: "true",
			SettingKey: core.DesktopApprovalSettingKey,
		},
	} {
		if _, _, err := state.Apply(op, now); err != nil {
			t.Fatal(err)
		}
		if err := led.Append(firstSerial+uint64(offset), now, op); err != nil {
			t.Fatal(err)
		}
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return dir, path, bytes
}
