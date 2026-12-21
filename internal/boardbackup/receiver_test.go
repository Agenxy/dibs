// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package boardbackup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupReceiverVerifiesBeforePublishingAndPruning(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "receiver")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	const storage = "scratch-receiver"
	call := func(now time.Time, request receiverRequest, payload string) (receiverReply, error) {
		t.Helper()
		var in, out bytes.Buffer
		if err := json.NewEncoder(&in).Encode(request); err != nil {
			t.Fatal(err)
		}
		in.WriteString(payload)
		err := receive(t.Context(), dir, 2, storage, now, &in, &out)
		var reply receiverReply
		if err == nil {
			if err := json.NewDecoder(&out).Decode(&reply); err != nil {
				t.Fatal(err)
			}
		}
		return reply, err
	}
	add := func(now time.Time, payload string) StoredArchive {
		t.Helper()
		request := backupAddRequest(storage, payload)
		reply, err := call(now, request, payload)
		if err != nil || reply.Stored == nil || reply.Stored.SHA256 != request.Receipt.SHA256 {
			t.Fatalf("add: %+v, %v", reply, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, archiveName(*reply.Stored)))
		if err != nil || string(data) != payload {
			t.Fatalf("published bytes do not match: %v", err)
		}
		return *reply.Stored
	}
	list := func(want ...StoredArchive) {
		t.Helper()
		reply, err := call(day, receiverRequest{Action: "list", Storage: storage}, "")
		if err != nil || len(reply.Archives) != len(want) {
			t.Fatalf("list: %+v, %v", reply, err)
		}
		for i, archive := range want {
			if reply.Archives[i] != archive {
				t.Fatalf("list[%d]: %+v want %+v", i, reply.Archives[i], archive)
			}
		}
	}
	first := add(day, "one")
	if retry := add(day, "one"); retry != first {
		t.Fatalf("same-content retry changed the receipt: %+v", retry)
	}
	second := add(day.AddDate(0, 0, 1), "two")
	thirdDay := day.AddDate(0, 0, 2)
	for _, tc := range []struct {
		name    string
		at      time.Time
		request receiverRequest
		body    string
	}{
		{"same day different backup", day.AddDate(0, 0, 1), backupAddRequest(storage, "new"), "new"},
		{"clock moved backwards", day.AddDate(0, 0, -1), backupAddRequest(storage, "old"), "old"},
		{"changed ciphertext", thirdDay, backupAddRequest(storage, "yes"), "bad"},
		{"truncated ciphertext", thirdDay, backupAddRequest(storage, "full"), "fu"},
		{"appended ciphertext", thirdDay, backupAddRequest(storage, "full"), "full data"},
		{"wrong storage computer", thirdDay, backupAddRequest("elsewhere", "new"), "new"},
		{"delete", thirdDay, receiverRequest{Action: "delete", Storage: storage}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := call(tc.at, tc.request, tc.body); err == nil {
				t.Fatal("unsafe or interrupted operation succeeded")
			}
			list(first, second)
		})
	}
	third := add(thirdDay, "three")
	list(second, third)
	if _, err := os.Stat(filepath.Join(dir, archiveName(first))); !os.IsNotExist(err) {
		t.Fatalf("oldest archive was not pruned: %v", err)
	}
}

func backupAddRequest(storage, payload string) receiverRequest {
	digest := sha256.Sum256([]byte(payload))
	receipt := Receipt{
		SHA256: hex.EncodeToString(digest[:]), Bytes: int64(len(payload)),
		Cut: ReceiptCut{Node: "fixture", At: time.Date(2026, time.December, 21, 0, 0, 0, 0, time.UTC)}, Sig: make([]byte, ed25519.SignatureSize),
	}
	return receiverRequest{Action: "add", Storage: storage, Receipt: &receipt}
}

func TestBackupReceiverRejectsAChangedAlreadyPublishedArchive(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "receiver")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	const payload = "sealed bytes"
	request := backupAddRequest("archive-host", payload)
	call := func() error {
		line, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		in := io.MultiReader(bytes.NewReader(line), strings.NewReader("\n"+payload))
		return receive(context.Background(), dir, DefaultKeep, request.Storage, now, in, io.Discard)
	}
	if err := call(); err != nil {
		t.Fatal(err)
	}
	archive := StoredArchive{Day: now.UTC().Format(time.DateOnly), SHA256: request.Receipt.SHA256, Bytes: request.Receipt.Bytes}
	if err := os.WriteFile(filepath.Join(dir, archiveName(archive)), []byte("wrong bytes!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := call(); err == nil || !strings.Contains(err.Error(), "ciphertext receipt") {
		t.Fatalf("retry confirmed an altered on-disk archive: %v", err)
	}
}
