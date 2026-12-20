// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/humankey"
)

func TestHostDeviceKeyIsSilentPrivateStableAndConcurrent(t *testing.T) {
	dir := t.TempDir()
	k := deviceKey{file: filepath.Join(dir, "host-human.key")}
	var wg sync.WaitGroup
	pubs := make(chan string, 8)
	for range 8 {
		wg.Go(func() {
			pub, err := k.Create()
			if err != nil {
				t.Error(err)
				return
			}
			pubs <- pub
		})
	}
	wg.Wait()
	close(pubs)
	var first string
	for pub := range pubs {
		if first == "" {
			first = pub
		}
		if pub != first {
			t.Fatal("concurrent attachments created different device authority")
		}
	}
	info, err := os.Stat(k.file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("unsafe key mode: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, relayKeyFile)); !os.IsNotExist(err) {
		t.Fatal("automatic key touched the protected legacy key")
	}
	store := humankey.NewHostStore(dir)
	key, err := store.AddHost(first, "laptop", 1, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	message := humankey.SessionMessage("board", "nonce")
	sig, err := k.Sign(message, "no prompt")
	if err != nil || humankey.Verify(key, message, sig) != nil {
		t.Fatalf("device signing interoperability: %v", err)
	}
	legacy, err := humankey.NewStore(dir).List()
	if err != nil || len(legacy) != 0 {
		t.Fatalf("old reader sees automatic key: %+v %v", legacy, err)
	}
	if err := os.Chmod(k.file, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Create(); err == nil {
		t.Fatal("device signer accepted a publicly readable key")
	}
}
