// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testport"
)

// Use the production upload writer, not a hand-stamped op: omitting its recorded
// admission decision must fail this actual-daemon startup regression too.
func TestDaemonBootsAfterLoweringBlobLimits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		custody bool
	}{{"explicit-client", false}, {"bridge-custody", true}} {
		t.Run(tc.name, func(t *testing.T) { testDaemonBlobLimitBoot(t, tc.custody) })
	}
}

func testDaemonBlobLimitBoot(t *testing.T, custody bool) {
	t.Helper()
	dir := privateDaemonFixtureDir(t)
	const node = "blob-limit-boot"
	if err := os.WriteFile(filepath.Join(dir, "node_id"), []byte(node), 0o600); err != nil {
		t.Fatal(err)
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), node, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = journal.Close() })
	store, err := blobstore.New(dir, box)
	if err != nil {
		t.Fatal(err)
	}
	limits := core.DefaultLimits()
	limits.MaxBlobSize++
	e := engine.New(core.NewState(node, limits), journal, nil)
	e.SetBlobs(store)
	ctx, cancel := context.WithCancel(context.Background())
	finished := make(chan struct{})
	go func() { e.Run(ctx); close(finished) }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			cancel()
			<-finished
		}
	})
	r, err := e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "worker", AgentKind: core.KindPersistent, BridgeCredentialCustody: custody,
	})
	if err != nil {
		t.Fatal(err)
	}
	if old := os.Getenv("DIBS_TEST_BLOB_OLD_DAEMON"); old != "" {
		out, err := oldBlobReaderCheck(t, old, dir)
		if err != nil {
			t.Fatalf("actual old reader rejected the pre-feature positive control: %v %s", err, out)
		}
		t.Log("actual old reader accepted the pre-feature ledger control")
	}
	if _, err := e.PutBlob(ctx, r["token"].(string), make([]byte, limits.MaxBlobSize), "", "application/octet-stream"); err != nil {
		t.Fatalf("high-limit production upload: %v", err)
	}
	cancel()
	<-finished
	stopped = true
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	// Defaults lower MaxBlobSize; the configured store cap is lower too. Past
	// accepted bytes remain history, rather than being re-admitted on restart.
	config := "insecure_plaintext = true\n[limits]\nblob_store_bytes = 67108864\n"
	if err := os.WriteFile(filepath.Join(dir, "dibs.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	bootLimitLedger(t, dir)
	if old := os.Getenv("DIBS_TEST_BLOB_OLD_DAEMON"); old != "" {
		assertOldBlobReaderRefused(t, old, dir, "ledger")
	}
	// Enter the real compactor on every gate: its header must retain the
	// writer's feature after the operation leaves the retained ledger tail.
	path := filepath.Join(dir, "ledger.jsonl")
	compactor, err := ledger.Open(path, node, box)
	if err != nil {
		t.Fatal(err)
	}
	compactor.KeepHistory(time.Nanosecond)
	_, replayErr := compactor.Replay(core.NewState(node, core.DefaultLimits()))
	closeErr := compactor.Close()
	if replayErr != nil || closeErr != nil {
		t.Fatalf("compaction: %v %v", replayErr, closeErr)
	}
	header, exists, err := ledger.SnapshotAnchor(path)
	if err != nil || !exists || !slices.Contains(header.Features, core.FeatureBlobAdmissionInputs) {
		t.Fatalf("compactor lost the production writer's feature: %+v %v", header, err)
	}
	if custody && !slices.Contains(header.Features, core.FeatureAgentCredentialPair) {
		t.Fatal("composed snapshot lost the bridge-custody feature:", header.Features)
	}
	if old := os.Getenv("DIBS_TEST_BLOB_OLD_DAEMON"); old != "" {
		assertOldBlobReaderRefused(t, old, dir, "snapshot")
	}
	bootLimitLedger(t, dir)
}

func assertOldBlobReaderRefused(t *testing.T, old, dir, format string) {
	t.Helper()
	out, err := oldBlobReaderCheck(t, old, dir)
	if err == nil || !strings.Contains(string(out), "recorded-blob-inputs/v1") ||
		!strings.Contains(string(out), "upgrade dibd") {
		t.Fatalf("actual old reader did not refuse %s at feature fence: %v %s", format, err, out)
	}
	t.Logf("actual old reader %s refused before blob fold: %s", format, strings.TrimSpace(string(out)))
}

func oldBlobReaderCheck(t *testing.T, old, dir string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	port := testport.Reserve(t, "tcp", "127.0.0.1:0")
	port.Release(t) // -check validates the address but never serves it
	cmd := procexec.Command(ctx, old, "-dir", dir, "-check", "-allow-parallel", "-addr", port.Addr)
	cmd.Env = append(nativeProbeEnv(t.TempDir(), "", ""), "DIBS_NOTIFY=off")
	return cmd.CombinedOutput()
}
