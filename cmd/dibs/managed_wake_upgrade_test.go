// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagedReplacementWakeAfterBridgeUpgrade(t *testing.T) {
	f, lines := managedWakeUpgradeFixture(t)
	refuseFixtureMailbox(t, f)
	explicit := custodyFixtureCall(t, f, "register", map[string]any{
		"name": "old-explicit-holder", "nonce": "synthetic-upgrade-explicit-holder",
	})
	const name = "managed-upgrade-replacement"
	replacement := custodyFixtureCall(t, f, "register", map[string]any{"name": name, "kind": "persistent"})
	id, ok := replacement["agent_id"].(string)
	if !ok || replacement["credential_mode"] != "bridge" || replacement["token"] != nil ||
		explicit["agent_id"] == nil || explicit["agent_id"] == id {
		t.Fatal("setup: expected separate explicit and managed seats")
	}
	record := savedRecoveryCredential(t, f, name)
	if live, holds := f.eng.StreamStanding(t.Context(), record.Token, recoveryFixtureThread); !live || holds {
		t.Fatal("setup: replacement must be live without holding the physical session")
	}
	sender := f.direct(t, "register", map[string]any{
		"name": "upgrade-wake-sender", "nonce": "synthetic-upgrade-wake-sender",
	})
	const body = "replacement mail waiting across bridge upgrade"
	sendRecoveryQuestion(t, f, sender["token"], id, body)
	if live, _ := f.eng.SelfWaking(id); live {
		t.Fatal("setup: first bridge already had a native wake route to carry")
	}
	lifecycles := f.forwardedRegisters.Load()
	upgradeWakeFixture(t, f)
	// Stay idle after the exec. The only input after swapping the file was
	// an anonymous catalog call, which neither registers nor reads mail.
	expectOneRecoveryWake(t, lines, body)
	waitRecoverySelfWake(t, f, id)
	if f.forwardedRegisters.Load() != lifecycles {
		t.Fatal("the replacement route was restored by registering again")
	}
}

func TestSavedWakeUpgradeRetriesOnlyAfterAnAuthenticatedManagedCall(t *testing.T) {
	f, lines := managedWakeUpgradeFixture(t)
	saved := custodyFixtureCall(t, f, "register", map[string]any{"name": "saved-wake-holder"})
	explicit := custodyFixtureCall(t, f, "register", map[string]any{
		"name": "explicit-wake-holder", "nonce": "synthetic-explicit-wake-recovery",
	})
	id, ok := saved["agent_id"].(string)
	if !ok || saved["credential_mode"] != "bridge" || explicit["token"] == nil {
		t.Fatal("setup: expected both a saved and an explicit mailbox")
	}
	var attempted atomic.Int32
	finished := make(chan struct{})
	refuse := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		if attempted.Add(1) == 2 {
			close(finished)
		}
	}))
	f.nativeMailboxAPI.Store(&refuse)
	upgradeWakeFixture(t, f)
	select {
	case <-finished:
	case <-time.After(4 * time.Second):
		t.Fatal("startup did not try both logical candidates")
	}
	// A different, explicitly supplied token remains usable without taking
	// ownership of the primary saved route.
	assertCustodyCall(t, custodyFixtureCall(t, f, "seat_status", map[string]any{
		"token": explicit["token"], "agent": explicit["agent_id"],
	}), true)
	child := map[string]any{"token": explicit["token"], "agent": explicit["agent_id"]}
	folder := principalDirectory(f.dir)
	lane, live := readPrincipalLane(filepath.Join(folder, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
	if !live || len(stampPrincipalInput(folder, recoveryFixtureThread, lane, "seat_status", "wake-upgrade-child", child, time.Now())) == 0 {
		t.Fatal("setup: could not verify the descendant's explicit call")
	}
	assertCustodyCall(t, f.call("seat_status", child), true)
	if live, _ := f.eng.SelfWaking(id); live {
		t.Fatal("an explicit credential qualified the saved route")
	}
	assertCustodyCall(t, custodyFixtureCall(t, f, "seat_status", map[string]any{"agent": "missing-upgrade-seat"}), false)
	if got := collect(lines, 1, 200*time.Millisecond); len(got) != 0 || attempted.Load() != 2 {
		t.Fatalf("explicit, child or unsuccessful call retried confirmation, attempts=%d, frames=%d", attempted.Load(), len(got))
	}
	f.nativeMailboxAPI.Store(nil)
	// A genuine authenticated read by the saved mailbox can retry. It does
	// not read or consume waiting mail, and no lifecycle tool is involved.
	assertCustodyCall(t, custodyFixtureCall(t, f, "seat_status", map[string]any{"agent": id}), true)
	waitRecoverySelfWake(t, f, id)
	sender := f.direct(t, "register", map[string]any{
		"name": "retry-wake-sender", "nonce": "synthetic-retry-wake-sender",
	})
	const body = "first wake after a successful managed tool call"
	sendRecoveryQuestion(t, f, sender["token"], id, body)
	expectOneRecoveryWake(t, lines, body)
}

func TestSavedWakeUpgradeRequiresFreshDaemonConfirmation(t *testing.T) {
	f, lines := managedWakeUpgradeFixture(t)
	saved := custodyFixtureCall(t, f, "register", map[string]any{"name": "saved-unconfirmed-wake"})
	id, ok := saved["agent_id"].(string)
	if !ok || saved["credential_mode"] != "bridge" {
		t.Fatal("setup: expected current managed custody")
	}
	var attempts atomic.Int32
	refused := make(chan struct{})
	unsupported := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Ordinary primary subscriptions can support this legacy daemon.
		// Reconstructing a native route from saved custody needs a positive
		// receipt even when its logical session is the physical UUID.
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":"dibs-native-mailbox","error":{"code":-32601}}`))
		if attempts.Add(1) == 2 {
			close(refused)
		}
	}))
	f.nativeMailboxAPI.Store(&unsupported)
	upgradeWakeFixture(t, f)
	select {
	case <-refused:
	case <-time.After(4 * time.Second):
		t.Fatal("setup: the restored primary did not request native confirmation")
	}
	sender := f.direct(t, "register", map[string]any{
		"name": "unconfirmed-wake-sender", "nonce": "synthetic-unconfirmed-wake-sender",
	})
	sendRecoveryQuestion(t, f, sender["token"], id, "awaiting positive confirmation")
	if got := collect(lines, 1, 300*time.Millisecond); len(got) != 0 {
		t.Fatal("an unconfirmed managed route wrote to the session")
	}
	if live, _ := f.eng.SelfWaking(id); live || attempts.Load() != 2 {
		t.Fatal("an unconfirmed managed route claimed the mailbox or retried while idle")
	}
}

func TestManagedWakeUpgradeRefusesAResolvedButDifferentNativeSession(t *testing.T) {
	f, lines := managedWakeUpgradeFixture(t)
	saved := custodyFixtureCall(t, f, "register", map[string]any{"name": "previous-session-mailbox"})
	id, ok := saved["agent_id"].(string)
	if !ok || saved["credential_mode"] != "bridge" {
		t.Fatal("setup: expected saved custody in the original native session")
	}
	var confirmations atomic.Int32
	observe := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		confirmations.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	f.nativeMailboxAPI.Store(&observe)
	writeCustodySessionWithSocket(t, f.dir, "01a10520-0000-7000-8000-000000000099", f.wakeSocket)
	upgradeWakeFixture(t, f)
	// The current session's catalog works. It has no saved credential and
	// cannot even attempt native confirmation for the previous session.
	f.exchange("tools/list", map[string]any{})
	sender := f.direct(t, "register", map[string]any{
		"name": "different-session-sender", "nonce": "synthetic-different-session-sender",
	})
	sendRecoveryQuestion(t, f, sender["token"], id, "previous session only")
	if got := collect(lines, 1, 200*time.Millisecond); len(got) != 0 || confirmations.Load() != 0 {
		t.Fatalf("a different native session reached the saved route, confirmations=%d, frames=%d", confirmations.Load(), len(got))
	}
}

func managedWakeUpgradeFixture(t *testing.T) (*recoveryStdio, <-chan string) {
	t.Helper()
	f := newRefusedResumeFixture(t, nil)
	f.wakeSocket = sockPath(t)
	lines := listenLines(t, f.wakeSocket)
	f.bridgeTestBinary = filepath.Join(t.TempDir(), "dibs-bridge-fixture")
	if err := copyFixtureImage(os.Args[0], f.bridgeTestBinary); err != nil {
		t.Fatal(err)
	}
	// Start with sockets off so the first image cannot carry qualification
	// for this mailbox. The fresh image will read the enabled policy.
	f.restart()
	assertCustodyOpening(t, f.exchange("server/discover", map[string]any{
		"_meta": map[string]any{
			"io.modelcontextprotocol/protocolVersion": "2026-07-28",
			"io.modelcontextprotocol/clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
		},
	}), true)
	return f, lines
}

func upgradeWakeFixture(t *testing.T, f *recoveryStdio) {
	t.Helper()
	config := filepath.Join(f.dir, "dibs.toml")
	raw, err := os.ReadFile(config)
	if err != nil || !bytes.Contains(raw, []byte("sockets = false")) {
		t.Fatal("setup: fixture is missing explicit disabled socket policy")
	}
	if err := os.WriteFile(config, bytes.Replace(raw, []byte("sockets = false"), []byte("sockets = true"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	replaceColdBridgeImage(t, f.bridgeTestBinary)
	var catalog struct {
		Result json.RawMessage `json:"result"`
	}
	reply := f.exchange("tools/list", map[string]any{})
	if json.Unmarshal(reply, &catalog) != nil || len(catalog.Result) == 0 {
		t.Fatal("setup: the catalog call needed to reach the exec point failed")
	}
	t.Cleanup(func() {
		if stderr := f.stopAndReadStderr(); !strings.Contains(stderr, "bridge upgrading in place") {
			t.Error("setup: the bridge did not take the in-place exec path")
		}
	})
}
