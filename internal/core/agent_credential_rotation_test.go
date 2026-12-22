// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func rotationFixture(t *testing.T) (*State, Op) {
	t.Helper()
	state := NewState("rotation-fixture", DefaultLimits())
	const session = "rotation-fixture-session"
	mustApply(t, state, &Op{
		Kind: OpRegister, Name: "worker", AgentKind: KindPersistent,
		NewToken: "fixture-before-token", Nonce: "fixture-before-nonce", SessionID: session,
	}, t0)
	return state, Op{
		Kind: OpRotateAgentCredentials, To: "worker", SessionID: session, Token: "fixture-before-token",
		NewToken: strings.Repeat("a", 64), MintedNonce: strings.Repeat("b", 64),
	}
}

func TestAgentCredentialRotationCommitsOneCheckpoint(t *testing.T) {
	state, op := rotationFixture(t)
	worker := state.Agents[op.To]
	oldNonce := worker.Nonce
	if state.HasAgentCredentialData() {
		t.Fatal("explicit mailbox unexpectedly requires a rotation-aware reader")
	}
	if err := state.Admit(&op); err != nil {
		t.Fatal(err)
	}
	serial := state.Serial + 1
	rotatedAt := t0.Add(time.Minute)
	receipt, events, err := state.Apply(&op, rotatedAt)
	if err != nil || len(events) != 1 || events[0].Type != AgentCredentialsRotated || events[0].Serial != serial {
		t.Fatalf("rotation did not record one event at serial %d: %v", serial, err)
	}
	if state.Serial != serial || receipt["serial"] != serial ||
		receipt["credential_generation"] != uint64(1) || !worker.LastCoordination.Equal(rotatedAt) {
		t.Fatal("rotation did not record one checkpoint and its receipt")
	}
	if state.AgentByToken(op.Token) != nil || state.AgentByToken(op.NewToken) != worker ||
		state.Nonces[oldNonce] != "" || state.Nonces[op.MintedNonce] != worker.ID ||
		!worker.BridgeCredentialCustody || !state.HasAgentCredentialData() {
		t.Fatal("rotation did not replace the pair on the existing mailbox")
	}
	requireRotationError(t, state.MergedNonceError(oldNonce), "E_NONCE_RETIRED")

	op.Token = op.NewToken
	if err := state.Admit(&op); err != nil {
		t.Fatal(err)
	}
	retry, events, err := state.Apply(&op, rotatedAt.Add(time.Minute))
	if err != nil || events != nil || state.Serial != serial ||
		!reflect.DeepEqual(retry, receipt) || !worker.LastCoordination.Equal(rotatedAt) {
		t.Fatal("retry of the committed pair advanced or changed the original checkpoint")
	}
}

func TestAgentCredentialRotationRefusalsPreserveThePair(t *testing.T) {
	state, op := rotationFixture(t)
	peer := regPersistent(t, state, "peer", strings.Repeat("c", 64), strings.Repeat("d", 64), t0)
	worker := state.Agents[op.To]
	serial := state.Serial
	oldToken, oldNonce := worker.Token, worker.Nonce
	for _, test := range []struct {
		name, code string
		change     func(*Op)
	}{
		{"other mailbox", "E_BAD_TOKEN", func(op *Op) { op.To = peer.ID }},
		{"missing session", "E_CREDENTIAL_SESSION", func(op *Op) { op.SessionID = "" }},
		{"different session", "E_CREDENTIAL_SESSION", func(op *Op) { op.SessionID = "different-fixture-session" }},
		{"short token", "E_BAD_ARG", func(op *Op) { op.NewToken = "short" }},
		{"nonhex nonce", "E_BAD_ARG", func(op *Op) { op.MintedNonce = strings.Repeat("z", 64) }},
		{"same token and nonce", "E_BAD_ARG", func(op *Op) { op.MintedNonce = op.NewToken }},
		{"stale expected generation", "E_CREDENTIAL_GENERATION", func(op *Op) { op.ExpectedCredentialGeneration = 1 }},
		{"existing token", "E_BAD_ARG", func(op *Op) { op.NewToken = peer.Token }},
		{"existing nonce", "E_BAD_ARG", func(op *Op) { op.MintedNonce = peer.Nonce }},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := op
			test.change(&candidate)
			requireRotationError(t, state.Admit(&candidate), test.code)
			if state.Serial != serial || worker.Token != oldToken || worker.Nonce != oldNonce ||
				worker.CredentialGeneration != 0 || !worker.LastCoordination.Equal(t0) {
				t.Fatal("a refused rotation changed the mailbox")
			}
		})
	}
}

func requireRotationError(t *testing.T, err error, code string) {
	t.Helper()
	var rejection *Error
	if !errors.As(err, &rejection) || rejection.Code != code {
		t.Fatalf("wanted rotation error %s, got %v", code, err)
	}
}
