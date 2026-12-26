// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestPreparedUpgradeStoreDoesNotNeedParentWriteAccess(t *testing.T) {
	if !localtransport.Supported() || os.Geteuid() == 0 {
		t.Skip("requires ordinary-user directory permissions")
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	setParentMode := func(mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(parent, mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { setParentMode(0o700) })
	store := UpgradeStore(filepath.Join(parent, "board"))
	setParentMode(0o500)
	if err := PrepareUpgradeStore(store); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("expected startup's missing-sibling permission error, got %v", err)
	}
	setParentMode(0o700)
	if err := os.Mkdir(store, 0o700); err != nil {
		t.Fatal(err)
	}
	setParentMode(0o500)
	if err := PrepareUpgradeStore(store); err != nil {
		t.Fatalf("upgrade-cut preparation with a pre-created private sibling: %v", err)
	}
	if _, err := os.MkdirTemp(store, ".staging-"); err != nil {
		t.Fatalf("serving account could not stage a copy: %v", err)
	}
}

func stoppedUpgradeFixture(t *testing.T) (string, UpgradeCut, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const node = "upgrade-fixture"
	for name, value := range map[string]string{
		"node_id": node, "local.secret": "fixture-only",
		"harness-session-nonces-v1.json": `{"unfiltered":"fixture-only"}`,
		"dibd.log":                       "discard this log",
		"invites.lock":                   "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"rollback-abc", "bridge-principals"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := blobstore.New(dir, box)
	if err != nil {
		t.Fatal(err)
	}
	id, size, err := store.Put([]byte("scratch encrypted attachment"), 1024)
	if err != nil {
		t.Fatal(err)
	}
	l, err := ledger.Open(filepath.Join(dir, ledgerName), node, box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	limits := core.DefaultLimits()
	state := core.NewState(node, limits)
	at := time.Now().Add(-2 * time.Hour)
	for _, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "worker", NewToken: "fixture-token"},
		{Kind: core.OpPutBlob, Token: "fixture-token", Blob: id, Size: size},
	} {
		if _, _, err := state.Apply(op, at); err != nil {
			t.Fatal(err)
		}
		if err := l.Append(state.Serial, at, op); err != nil {
			t.Fatal(err)
		}
	}
	l.KeepHistory(time.Hour)
	state = core.NewState(node, limits)
	if _, err := l.Replay(state); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.Anchor(); !ok {
		t.Fatal("fixture failed to compact")
	}
	receipt := UpgradeCut{Previous: "/retained-payload", Check: UpgradeCheck{
		Build: "candidate-fixture", Cut: Manifest{
			Version: 1, Node: node, Serial: state.Serial, Head: l.HeadHash(), At: at, Limits: limits,
		},
	}}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return dir, receipt, id
}

func TestUpgradeCutIsPrivateAndCompleteBeforePublication(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("private local directory enforcement is unavailable")
	}
	dir, receipt, id := stoppedUpgradeFixture(t)
	store := UpgradeStore(dir)
	refusal := errors.New("previous daemon refused fixture")
	_, err := SaveUpgradeCut(t.Context(), dir, store, receipt, func(string) error { return refusal })
	if !errors.Is(err, refusal) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(store); err != nil || len(entries) != 0 {
		t.Fatalf("the failed cut was published: %v, %v", entries, err)
	}
	verified := false
	path, err := SaveUpgradeCut(t.Context(), dir, store, receipt, func(stage string) error {
		state, box, err := Replay(stage, receipt.Check.Cut)
		if err != nil {
			return err
		}
		if state.Blobs[id] == nil {
			t.Fatal("retained blob missing from the snapshot")
		}
		verified = true
		return CheckBlobs(t.Context(), stage, box, state)
	})
	if err != nil || !verified {
		t.Fatalf("verified copy: %v", err)
	}
	for name, mode := range map[string]os.FileMode{".": 0o700, "key": 0o600, ledger.SnapshotName: 0o600} {
		info, err := os.Stat(filepath.Join(path, name))
		if err != nil || info.Mode().Perm() != mode {
			t.Fatalf("wrong mode for %s: %v, %v", name, info, err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(path, "harness-session-nonces-v1.json"))
	if err != nil || string(raw) != `{"unfiltered":"fixture-only"}` {
		t.Fatal("same-host recovery data was filtered")
	}
	for _, name := range []string{"dibd.log", "invites.lock", "rollback-abc", "bridge-principals"} {
		if _, err := os.Lstat(filepath.Join(path, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("excluded file %s: %v", name, err)
		}
	}
	if err := CheckRestoreStart(path, false); err == nil {
		t.Fatal("a saved cut could be started like an active profile")
	}
}

func TestUpgradeCutRefusesMissingBlobAndUnsafeControls(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("private local directory enforcement is unavailable")
	}
	dir, receipt, id := stoppedUpgradeFixture(t)
	name, err := blobstore.BlobFileName(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "blobs", name)); err != nil {
		t.Fatal(err)
	}
	verify := func(string) error { t.Fatal("incomplete copy reached verification"); return nil }
	if _, err := SaveUpgradeCut(t.Context(), dir, UpgradeStore(dir), receipt, verify); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing blob: %v", err)
	}
	if err := os.Symlink("local.secret", filepath.Join(dir, "admin.hash")); err != nil {
		t.Fatal(err)
	}
	if _, err := UpgradeStateBytes(dir); err == nil {
		t.Fatal("symlink treated as a regular control file")
	}
}

func TestUpgradeCutsArePrunedOnlyOnExplicitHealthyCutover(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("private local directory enforcement is unavailable")
	}
	dir, receipt, _ := stoppedUpgradeFixture(t)
	store := UpgradeStore(dir)
	var staged []string
	for range 3 {
		path, err := SaveUpgradeCut(t.Context(), dir, store, receipt, func(string) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		staged = append(staged, path)
	}
	if _, err := os.Stat(staged[0]); err != nil {
		t.Fatal("the act of saving pruned a prior cut")
	}
	if err := PruneUpgradeCuts(store, receipt.Check.Cut.Node, staged[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(staged[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oldest cut remains: %v", err)
	}
	for _, path := range staged[1:] {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}
