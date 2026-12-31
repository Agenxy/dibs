// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package boardbackup

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
		err := receiveAt(t.Context(), dir, 2, storage, now, true, &in, &out)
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
		data, err := os.ReadFile(filepath.Join(dir, reply.Stored.Name))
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
	_, newSigner, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	request := backupAddRequest(storage, "new-signer")
	if err := request.Receipt.sign(newSigner); err != nil {
		t.Fatal(err)
	}
	rotated, err := call(day.AddDate(0, 0, 1), request, "new-signer")
	if err != nil || rotated.Stored == nil {
		t.Fatalf("new signer could not store an archive on an occupied day: %+v %v", rotated, err)
	}
	list(first, second, *rotated.Stored)
	previous := *rotated.Stored
	var sameDay []StoredArchive
	for i := range 8 {
		sameDay = append(sameDay, add(day.AddDate(0, 0, 1), fmt.Sprintf("extra %d", i)))
		current := sameDay[len(sameDay)-1]
		if current.Name <= previous.Name || current.Day != previous.Day {
			t.Fatalf("archive names do not preserve receipt order on the same day: %+v -> %+v", previous, current)
		}
		previous = current
	}
	list(append([]StoredArchive{first}, sameDay[len(sameDay)-latestDayCopies:]...)...)
	third := add(thirdDay, "three")
	list(previous, third)
	for _, name := range []string{first.Name, first.Name + ".receipt.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("oldest archive component was not pruned: %v", err)
		}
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

func TestBackupReceiverStoresAndSeparatesWrongDateArchives(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "receiver")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const storage = "test-storage"
	day := time.Date(2026, time.December, 20, 12, 0, 0, 0, time.UTC)
	add := func(at time.Time, trusted bool, payload string) StoredArchive {
		t.Helper()
		var in, out bytes.Buffer
		if err := json.NewEncoder(&in).Encode(backupAddRequest(storage, payload)); err != nil {
			t.Fatal(err)
		}
		in.WriteString(payload)
		if err := receiveAt(t.Context(), dir, 1, storage, at, trusted, &in, &out); err != nil {
			t.Fatalf("backup was refused for its date: %v", err)
		}
		var reply receiverReply
		if err := json.NewDecoder(&out).Decode(&reply); err != nil || reply.Stored == nil {
			t.Fatalf("backup was not stored: %+v, %v", reply, err)
		}
		return *reply.Stored
	}
	datestamped := add(day, true, "normal backup")
	undated := add(day.AddDate(-12, 0, 0), true, "receiver time moved back")
	if undated.Day != "" {
		t.Fatalf("unconfirmed date published as chronological: %+v", undated)
	}
	future := add(day.AddDate(12, 0, 0), false, "kernel clock age unconfirmed")
	if future.Day != "" {
		t.Fatalf("kernel-unconfirmed future date published as chronological: %+v", future)
	}
	archives, err := listArchives(dir)
	if err != nil || len(archives) != 3 || archives[2] != datestamped {
		t.Fatalf("unconfirmed copy overwrote or outranked the dated copy: %+v, %v", archives, err)
	}
	next := add(day.AddDate(0, 0, 1), true, "trusted calendar next day")
	archives, err = listArchives(dir)
	if err != nil || len(archives) != 3 || archives[2] != next || archives[0].Day != "" || archives[1].Day != "" {
		t.Fatalf("day-based retention deleted an undated copy: %+v, %v", archives, err)
	}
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
	call := func(out io.Writer) error {
		line, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		in := io.MultiReader(bytes.NewReader(line), strings.NewReader("\n"+payload))
		return receiveAt(context.Background(), dir, DefaultKeep, request.Storage, now, true, in, out)
	}
	var replyBytes bytes.Buffer
	if err := call(&replyBytes); err != nil {
		t.Fatal(err)
	}
	var reply receiverReply
	if err := json.Unmarshal(replyBytes.Bytes(), &reply); err != nil || reply.Stored == nil {
		t.Fatalf("missing publication receipt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, reply.Stored.Name), []byte("wrong bytes!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := call(io.Discard); err == nil || !strings.Contains(err.Error(), "ciphertext receipt") {
		t.Fatalf("retry confirmed an altered on-disk archive: %v", err)
	}
}
