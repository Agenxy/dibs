// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestRewriteKeyOpensOldFormatAndRejectsOldKeyWithoutSnapshot(t *testing.T) {
	const old = `{"s":1,"t":"2026-07-22T12:00:00Z","n":"test","e":"register","prev":"","op":{"kind":"register","name":"worker","token":"old-format-fixture-token","nonce":"old-format-fixture-nonce"}}` + "\n"
	source := filepath.Join(t.TempDir(), "ledger.jsonl")
	if err := os.WriteFile(source, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	oldKey, err := LoadOrCreateKey(filepath.Join(filepath.Dir(source), "key"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "ledger.jsonl")
	newKey, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	state, before, after, err := RewriteKey(t.Context(), source, target, "test", core.DefaultLimits(), oldKey, newKey)
	if err != nil {
		t.Fatal(err)
	}
	if before == after || state.Serial != 1 || state.AgentByToken("old-format-fixture-token") == nil {
		t.Fatal("legacy record was not preserved and sealed")
	}
	assertLedgerFile(t, source, []byte(old))
	raw, err := os.ReadFile(target)
	if err != nil || bytes.Contains(raw, []byte("old-format-fixture")) {
		t.Fatalf("legacy token or nonce was not encrypted: %v", err)
	}
	r, err := OpenReadOnly(target, "test", oldKey)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	if _, err := r.Replay(core.NewState("test", core.DefaultLimits())); err == nil {
		t.Fatal("the old key could decrypt the re-encrypted ledger")
	}
}

func TestRewriteKeyKeepsAnchorWhenCompactionWasInterrupted(t *testing.T) {
	src, source := newLedger(t)
	base := core.NewState("test", core.DefaultLimits())
	apply(t, base, src, &core.Op{Kind: core.OpRegister, Name: "worker", NewToken: "fixture-token"}, t0)
	apply(t, base, src, &core.Op{Kind: core.OpRegister, Name: "reader", NewToken: "reader-token"}, t0)
	apply(t, base, src, &core.Op{
		Kind: core.OpSendMessage, Token: "fixture-token", To: "reader",
		MsgType: core.MsgNotify, Body: "retained fixture",
	}, t0.Add(3*time.Hour))
	full, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	src.KeepHistory(time.Hour)
	src.clock = func() time.Time { return t0.Add(3 * time.Hour) }
	if _, err := src.Replay(core.NewState("test", core.DefaultLimits())); err != nil {
		t.Fatal(err)
	}
	anchor, ok := src.Anchor()
	if !ok || anchor.Serial != 2 {
		t.Fatalf("fixture did not compact to serial 2: %+v", anchor)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	// Recreate the valid outcome of a crash after the new snapshot was
	// published while the untrimmed ledger was still present.
	if err := os.WriteFile(source, full, 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "ledger.jsonl")
	key, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	state, _, _, err := RewriteKey(t.Context(), source, target, "test", base.Limits, src.box, key)
	if err != nil || state.Messages[3].Body != "retained fixture" {
		t.Fatalf("interrupted compaction did not rekey: %v", err)
	}
	assertLedgerFile(t, source, full)
	newAnchor, ok, err := SnapshotAnchor(target)
	if err != nil || !ok || newAnchor.Head != anchor.Head || newAnchor.Serial != anchor.Serial {
		t.Fatalf("snapshot anchor changed: %+v, %v", newAnchor, err)
	}
	if n, _, err := Verify(target); err != nil || n != 1 {
		t.Fatalf("destination should contain only the retained tail: %d, %v", n, err)
	}
}

func assertLedgerFile(t *testing.T, path string, expected []byte) {
	t.Helper()
	if raw, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, expected) {
		t.Fatalf("source ledger changed: %v", err)
	}
}
