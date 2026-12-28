// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
		*r = bridgeCredential{
			Agent: "fixture", Name: "fixture", Nonce: "fixture-nonce", Token: "fixture-token",
			Transport: transport, PrivateOrigin: true, Generation: 1,
		}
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

func TestBridgeCredentialReadsFollowAnotherWriter(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	dir := filepath.Join(t.TempDir(), "board")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := newBridgeCredentialStore(dir, "claude:"+recoveryFixtureThread, "fixture-board")
	path := filepath.Join(dir, scopedNonceStore)
	// The rows another bridge writes. The same length keeps the size equal.
	write := func(token string) {
		t.Helper()
		record, _ := json.Marshal(bridgeCredential{Agent: "fixture", Nonce: "fixture-nonce", Token: token})
		if err := writeNonces(path, map[string]string{
			store.key: string(record), store.ownerKey: "fixture-board", "dir:v1:/fixture\x00worker": "nonce",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := store.change(nil); err != nil || got.Nonce != "" {
		t.Fatal("a missing cache did not read as empty", err)
	}
	for _, token := range []string{"token-one", "token-two", "token-six"} {
		write(token)
		for range 2 {
			if got, err := store.change(nil); err != nil || got.Token != token {
				t.Fatalf("the bridge kept an older credential after another bridge wrote %s (err %v)", token, err)
			}
		}
	}
	moved := newBridgeCredentialStore(dir, "claude:"+recoveryFixtureThread, "another-board")
	if _, err := moved.change(nil); !errors.Is(err, errCredentialBoardChanged) {
		t.Fatal("a read did not keep the board fence", err)
	}
	for _, damaged := range []string{"", "null", "[]", `{"a":1}`, `{"a":{"b":"c"}}`, `{"a":"b"`, `{"a":"b"} x`} {
		if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.change(nil); err == nil {
			t.Fatalf("a damaged cache %q read as valid", damaged)
		}
	}
	write("token-new")
	if err := os.Chmod(path, 0o644); err != nil { // #nosec G302 -- the exposure under test
		t.Fatal(err)
	}
	if _, err := store.change(nil); err == nil {
		t.Fatal("a cache other accounts can read was accepted")
	}
}

func TestBridgeCredentialRefusalSaysTheCallMayBeRepeated(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":7}`)
	for name, err := range map[string]error{
		"busy": fmt.Errorf("fixture: %w", paths.ErrNonceScopeBusy), "unreadable": errors.New("fixture"),
	} {
		got := custodyReadRefusal(line, err)
		if !bytes.Contains(got, []byte("not sent to the board")) || !bytes.Contains(got, []byte("same call")) ||
			strings.Contains(string(got), "resume") {
			t.Errorf("%s: the refusal does not say that the unsent call may be repeated: %s", name, got)
		}
	}
}
