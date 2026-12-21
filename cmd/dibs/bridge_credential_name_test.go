// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
)

func TestManagedBridgeKeepsRenamedMailbox(t *testing.T) {
	f, verified := newManagedNameFixture(t)
	id := requireManagedNameMailbox(t, verified("register", map[string]any{"name": "before-rename"}), "")
	verified("check_in", nil)
	requireRenameReceipt(t, verified("update", map[string]any{"name": "after-rename"}), id, "after-rename")
	requireManagedNameMailbox(t, verified("register", map[string]any{"name": "after-rename"}), id)

	separate := verified("register", map[string]any{"name": "unrelated-mailbox"})
	if separate["agent_id"] == nil || separate["agent_id"] == id || separate["token"] == nil {
		t.Fatal("an unrelated name did not open a separate explicit mailbox")
	}
	if managedNameRecord(t, f, id).Name != "after-rename" {
		t.Fatal("the separate mailbox changed the managed record")
	}
}

func TestManagedBridgeRepairsRenamedMailbox(t *testing.T) {
	for _, tool := range []string{"check_in", "register", "remembered nonce", "resume"} {
		t.Run(tool, func(t *testing.T) {
			f, verified := newManagedNameFixture(t)
			id := requireManagedNameMailbox(t, verified("register", map[string]any{"name": "before-rename"}), "")
			verified("check_in", nil)
			saved := managedNameRecord(t, f, id)
			requireRenameReceipt(t, f.direct(t, "update", map[string]any{
				"token": saved.Token, "name": "renamed-elsewhere",
			}), id, "renamed-elsewhere")
			if managedNameRecord(t, f, id).Name != "before-rename" {
				t.Fatal("the external rename unexpectedly reached the bridge store")
			}
			switch tool {
			case "register", "resume":
				requireManagedNameMailbox(t, verified(tool, nil), id)
			case "remembered nonce":
				requireManagedNameMailbox(t, verified("register", map[string]any{"nonce": saved.Nonce}), id)
			default:
				if verified(tool, nil)["board"] == nil {
					t.Fatal("the managed checkpoint did not return its roster")
				}
			}
			if managedNameRecord(t, f, id).Name != "renamed-elsewhere" {
				t.Fatal("the reply did not repair the managed name")
			}
			requireManagedNameMailbox(t, verified("register", map[string]any{
				"name": "renamed-elsewhere", "nonce": saved.Nonce,
			}), id)
		})
	}
}

func newManagedNameFixture(t *testing.T) (*recoveryStdio, func(string, map[string]any) map[string]any) {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioMode(t, "", "", true)
	t.Setenv("HOME", f.dir)
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "claude-code", "version": "2.1.310"},
	})
	folder := principalDirectory(f.dir)
	return f, func(tool string, args map[string]any) map[string]any {
		t.Helper()
		if args == nil {
			args = map[string]any{}
		}
		lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
		if !ok || len(stampPrincipalInput(folder, recoveryFixtureThread, lane, tool, "", args, time.Now())) == 0 {
			t.Fatal("fixture could not stamp the actual bridge lane")
		}
		return f.call(tool, args)
	}
}

func requireManagedNameMailbox(t *testing.T, reply map[string]any, wantedID string) string {
	t.Helper()
	id, _ := reply["agent_id"].(string)
	if id == "" || (wantedID != "" && id != wantedID) || reply["credential_mode"] != "bridge" ||
		reply["nonce"] != nil || reply["token"] != nil {
		t.Fatalf("wanted managed mailbox %q, got agent %q in mode %v (code %v)",
			wantedID, id, reply["credential_mode"], reply["code"])
	}
	return id
}

func requireRenameReceipt(t *testing.T, reply map[string]any, id, name string) {
	t.Helper()
	if reply["ok"] != true || reply["id"] != id || reply["name"] != name {
		t.Fatalf("the board did not confirm the rename of %q to %q", id, name)
	}
}

func managedNameRecord(t *testing.T, f *recoveryStdio, id string) bridgeCredential {
	t.Helper()
	entries, err := readBridgeCredentialMap(filepath.Join(f.dir, scopedNonceStore))
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range entries {
		var record bridgeCredential
		if json.Unmarshal([]byte(value), &record) == nil && record.Agent == id && record.Token != "" {
			return record
		}
	}
	t.Fatal("fixture could not find the managed record")
	return bridgeCredential{}
}
