// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

// Every Claude session on a computer shares one recovery cache. After a
// restart 17 bridges read a 147 MB cache on each call while holding the
// writers' lock; half of the calls were refused although none changed it.
func TestBridgeCredentialReadsDoNotWaitForAnotherBridge(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	dir := filepath.Join(t.TempDir(), "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const transport = "fixture-transport"
	store := newBridgeCredentialStore(dir, "claude:"+recoveryFixtureThread, "fixture-board")
	saved, err := store.change(func(r *bridgeCredential) (bool, error) {
		*r = bridgeCredential{Agent: "fixture", Name: "fixture", Nonce: "fixture-nonce", Token: "fixture-token",
			Transport: transport, PrivateOrigin: true, Generation: 1}
		return true, nil
	})
	if err != nil {
		t.Fatal("the fixture could not save its credential", err)
	}

	release, err := paths.LockNonceScope(filepath.Join(dir, nonceStore))
	if err != nil {
		t.Fatal("the fixture could not hold the other bridge's lock", err)
	}
	defer release()

	reads := map[string]func() (bridgeCredential, error){
		"plain":     func() (bridgeCredential, error) { return store.change(nil) },
		"transport": func() (bridgeCredential, error) { return store.onTransport(transport) },
		"rotation":  func() (bridgeCredential, error) { return store.stageCredentialRotation(transport) },
		"without entry": func() (bridgeCredential, error) {
			return newBridgeCredentialStore(dir, "claude:other", "fixture-board").onTransport(transport)
		},
	}
	for name, read := range reads {
		began := time.Now()
		got, err := read()
		if err != nil {
			t.Errorf("%s: an unchanged credential was refused because another bridge held the cache: %v", name, err)
			continue
		}
		if took := time.Since(began); took > time.Second {
			t.Errorf("%s: an unchanged credential waited %s for another bridge", name, took)
		}
		if name != "without entry" && got.Token != saved.Token || name == "without entry" && got.Nonce != "" {
			t.Errorf("%s: the read returned another credential", name)
		}
	}

	in, ok := parseBridgeCredentialInput(
		[]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"ack","arguments":{"token":"explicit-token"}}}`))
	if !ok {
		t.Fatal("the fixture call did not parse")
	}
	other := newBridgeCredentialStore(dir, "claude:explicit", "fixture-board")
	line, _ := json.Marshal(in.message)
	if out, _, refusal := in.prepareAuthenticated(line, bridgeCredentialCall{store: other}); refusal != nil || out == nil {
		t.Fatalf("a call with its own explicit token was refused: %s", refusal)
	}
}
