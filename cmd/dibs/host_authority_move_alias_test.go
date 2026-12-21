// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/supgang"
	"github.com/agenxy/dibs/internal/testport"
)

func testAuthorityAliasRoundTrip(t *testing.T, bins string) {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("owner-private host binding and local IPC are required")
	}
	const board = "alias-ledger-fixture"
	const source, destination = "alias-source-fixture", "alias-destination-fixture"
	adopted := strings.Repeat("a", 64)
	f := newDefaultJoinFixture(t, bins)
	t.Setenv(machineid.EnvOverride, source)
	writeJoinFixture(t, filepath.Join(f.backup, "node_id"), board)
	writeJoinFixture(t, filepath.Join(f.backup, "machine"), machineid.Fingerprint()+"\n")
	writeJoinFixture(t, filepath.Join(f.backup, "local.secret"), strings.Repeat("c", 64))
	writeJoinFixture(t, filepath.Join(f.backup, supgang.NodeIDFile), adopted+"\n")
	receipts := t.TempDir()
	writeJoinFixture(t, filepath.Join(f.backup, "dibs.toml"), "[wake.exec.fixture]\nargv = [\"/usr/bin/touch\", \"{thread}\"]\n")
	rows := []aliasMoveRow{
		{"adopted-row", adopted, "c4cd550c-0f8d-4177-9ee7-20361f4154e4"},
		{"ledger-alias-row", board, "c4cd550c-0f8d-4177-9ee7-20361f4154e5"},
	}
	seedAliasMoveRows(t, f.backup, board, rows)

	command := func(machine, binary string, args ...string) *exec.Cmd {
		cmd := f.command(binary, args...)
		cmd.Dir = receipts
		cmd.Env = append(cmd.Env, "PATH="+filepath.Join(f.home, "no-supgang"),
			machineid.EnvOverride+"="+machine, "DIBS_DIR="+f.dir, "DIBS_NOTIFY=off", "DIBS_LOG_DEBUG=1")
		return cmd
	}
	serve := func(machine string) (string, func()) {
		port := testport.Reserve(t, "tcp", "127.0.0.1:0")
		port.Release(t)
		return port.Addr, startBoundMove(t, command(machine, "dibd", "-relocate", "-allow-parallel",
			"-dir", f.backup, "-addr", port.Addr), port.Addr)
	}
	if out, err := command(source, "dibs", "host", "bind", "--from", f.backup).CombinedOutput(); err != nil {
		t.Fatalf("bind original adopted identity: %v\n%s", err, out)
	}
	proveNewDestinationBinding(t, f, command, destination)
	address, stopDestination := serve(destination)
	saved, err := os.ReadFile(filepath.Join(f.backup, "host_id"))
	if err != nil {
		t.Fatal(err)
	}
	destinationID := strings.TrimSpace(string(saved))
	if destinationID == "" || destinationID == adopted || destinationID == board {
		t.Fatal("destination did not start with its own host ID")
	}
	assertMovedHostRows(t, f.backup, address, "alias-destination-inspector", destinationID,
		map[string]string{rows[0].name: adopted, rows[1].name: board})
	sendAliasMoveMail(t, f.backup, address, rows)
	stopDestination()
	for _, row := range rows {
		if _, err := os.Stat(filepath.Join(receipts, row.thread)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("destination tried a local wake for %s: %v", row.name, err)
		}
	}

	address, stopReturn := serve(source)
	defer stopReturn()
	assertMovedHostRows(t, f.backup, address, "alias-return-inspector", adopted,
		map[string]string{rows[0].name: adopted, rows[1].name: adopted})
	sendAliasMoveMail(t, f.backup, address, rows)
	for _, row := range rows {
		awaitAliasMoveWake(t, receipts, row)
	}
	for _, row := range rows {
		callMovedBoard(t, f.backup, address, "check_in", map[string]any{"token": row.token()}, new(map[string]any))
	}
	claim := func(row aliasMoveRow, path string, want bool) {
		result := make(map[string]any)
		callMovedBoard(t, f.backup, address, "claim", map[string]any{
			"token": row.token(), "path": filepath.Join(receipts, path), "mode": "exclusive",
		}, &result)
		if result["granted"] != want {
			t.Fatalf("claim by %s: granted=%v code=%v, want %v", row.name, result["granted"], result["code"], want)
		}
	}
	claim(rows[0], "shared-path", true)
	claim(rows[1], "shared-path", false)
	claim(rows[1], "other-path", true)
}

type aliasMoveRow struct {
	name, host, thread string
}

func (r aliasMoveRow) token() string { return "fixture-token-" + r.name }

func seedAliasMoveRows(t *testing.T, dir, board string, rows []aliasMoveRow) {
	t.Helper()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), board, box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = led.Close() }()
	then := time.Now().Add(-time.Hour)
	for i, row := range rows {
		op := &core.Op{
			Kind: core.OpRegister, AgentKind: core.KindPersistent, Name: row.name,
			Nonce: "fixture-nonce-" + row.name, NewToken: row.token(), SessionID: row.thread,
			Agent: &core.AgentInfo{HostID: row.host, Harness: "fixture"},
		}
		if err := led.Append(uint64(i+1), then, op); err != nil {
			t.Fatal(err)
		}
	}
}

func sendAliasMoveMail(t *testing.T, dir, address string, rows []aliasMoveRow) {
	t.Helper()
	var sender struct{ Token string }
	callMovedBoard(t, dir, address, "register", map[string]any{"name": "alias-move-sender"}, &sender)
	if sender.Token == "" {
		t.Fatal("mail sender registration failed")
	}
	callMovedBoard(t, dir, address, "check_in", map[string]any{"token": sender.Token}, new(map[string]any))
	for _, row := range rows {
		result := make(map[string]any)
		callMovedBoard(t, dir, address, "send", map[string]any{
			"token": sender.Token, "to": row.name, "type": "question", "body": "fixture mail",
		}, &result)
		if result["msg_serial"] == nil {
			t.Fatalf("mail to %s failed: code=%v", row.name, result["code"])
		}
	}
}

func awaitAliasMoveWake(t *testing.T, receipts string, row aliasMoveRow) {
	t.Helper()
	path := filepath.Join(receipts, row.thread)
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		if _, err := os.Stat(path); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("returned host never executed a local wake for %s", row.name)
}
