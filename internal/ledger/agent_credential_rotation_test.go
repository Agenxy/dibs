// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestCredentialRotationSealsThePairAndSurvivesCompaction(t *testing.T) {
	led, path := newLedger(t)
	state := core.NewState("test", core.DefaultLimits())
	const oldToken, oldNonce, alias = "fixture-old-token", "fixture-old-nonce", "fixture-merged-nonce"
	newToken, newNonce := strings.Repeat("b", 64), strings.Repeat("c", 64)
	apply(t, state, led, &core.Op{Kind: core.OpRegister, Name: "alias", NewToken: "fixture-source-token", Nonce: alias}, t0)
	apply(t, state, led, &core.Op{
		Kind: core.OpRegister, Name: "worker", NewToken: oldToken, Nonce: oldNonce, SessionID: "fixture-session",
	}, t0)
	apply(t, state, led, &core.Op{Kind: core.OpSweep, StaleAgents: []string{"alias"}}, t0)
	apply(t, state, led, &core.Op{
		Kind: core.OpMergeAgents, To: "alias", MergeInto: "worker",
		MergeActor: &core.MergeActor{ID: core.HumanActor, Authority: "human", Evidence: core.MergeEvidence{Known: true}},
	}, t0)
	if state.Nonces[alias] != "worker" {
		t.Fatal("fixture did not establish another live recovery nonce")
	}
	apply(t, state, led, &core.Op{
		Kind: core.OpRequireV24Features, RequiredFeatures: []string{core.FeatureAgentCredentialPair},
	}, t0)
	rotation := &core.Op{
		Kind: core.OpRotateAgentCredentials, To: "worker", SessionID: "fixture-session", Token: oldToken,
		NewToken: newToken, MintedNonce: newNonce,
	}
	if err := state.Admit(rotation); err != nil {
		t.Fatal(err)
	}
	rotatedAt := t0.Add(time.Minute)
	apply(t, state, led, rotation, rotatedAt)
	if !state.Agents["worker"].LastCoordination.Equal(rotatedAt) {
		t.Fatal("rotation did not record the actor's checkpoint")
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(raw, []byte(core.OpRotateAgentCredentials)) {
		t.Fatal("rotation did not reach the ledger")
	}
	for _, secret := range []string{oldToken, oldNonce, alias, newToken, newNonce} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("unsealed credential in the ledger")
		}
	}
	assertCompactionPreservesState(t, path, state, t0.Add(-time.Minute), t0.Add(time.Hour))

	// End the first writer's lifetime before reopening for compaction.
	// Windows cannot replace the ledger while the first handle is open.
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	compacted, err := Open(path, "test", led.box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = compacted.Close() }()
	compacted.KeepHistory(time.Hour)
	compacted.clock = func() time.Time { return t0.Add(24 * time.Hour) }
	replayed := core.NewState("test", core.DefaultLimits())
	if _, err := compacted.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	if !replayed.Agents["worker"].LastCoordination.Equal(rotatedAt) {
		t.Fatal("compaction lost the checkpoint recorded by rotation")
	}
	for _, nonce := range []string{oldNonce, alias} {
		var refused *core.Error
		err := replayed.Admit(&core.Op{Kind: core.OpRegister, Name: "worker", Nonce: nonce})
		if !errors.As(err, &refused) || refused.Code != "E_NONCE_RETIRED" || replayed.Nonces[nonce] != "" {
			t.Fatal("the compacted board lost a retirement")
		}
	}
	header, present, err := readSnapshotHeader(filepath.Join(filepath.Dir(path), SnapshotName))
	if err != nil || !present || !slices.Contains(header.Features, core.FeatureAgentCredentialPair) {
		t.Fatal("credential rotation no longer fences readers after compaction")
	}
	if replayed.AgentByToken(oldToken) != nil || replayed.AgentByToken(newToken) == nil ||
		replayed.Nonces[newNonce] != "worker" {
		t.Fatal("compaction did not retain the replacement pair")
	}
}
