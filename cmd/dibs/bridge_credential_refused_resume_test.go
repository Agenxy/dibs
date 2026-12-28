// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/localtransport"
)

func TestManagedMailboxRecoversFromRefusedResume(t *testing.T) {
	t.Run("registration lost before the board", func(t *testing.T) {
		f := newRefusedResumeFixture(t, nil)

		const name = "lost-registration"
		lead := f.direct(t, "register", map[string]any{"name": "fixture-coordinator", "nonce": "synthetic-coordinator"})
		coordinator, ok := lead["agent_id"].(string)
		if !ok || lead["token"] == nil {
			t.Fatal("could not establish a real coordinator")
		}
		if _, err := f.eng.GrantRoleByHuman(t.Context(), coordinator, core.RoleCoordinator); err != nil {
			t.Fatal(err)
		}
		assertCustodyCall(t, f.direct(t, "check_in", map[string]any{"token": lead["token"]}), true)

		f.dropBeforeRegister.Store(true)
		lost := custodyFixtureCall(t, f, "register", map[string]any{"name": name, "kind": "persistent"})
		if lost["rpc_error"] == nil || recoverySeatsByName(t, f, name) != 0 {
			t.Fatal("fixture did not lose registration before creating a seat")
		}
		saved := savedRecoveryCredential(t, f, name)
		if saved.Agent != "" || saved.Token != "" || saved.Nonce == "" {
			t.Fatal("registration did not leave an unconfirmed recovery nonce")
		}
		pending := custodyFixtureCall(t, f, "check_in", map[string]any{})
		if !strings.Contains(string(marshalFixtureResult(t, pending)), "recover its saved mailbox") {
			t.Fatal("bridge did not direct the caller to resume the reserved mailbox")
		}
		resumed, board := captureRecoveryResume(t, f)
		if board.code != "E_BAD_NONCE" || board.agent != "" {
			t.Fatalf("real board reply for the unregistered nonce had code %q and agent %q", board.code, board.agent)
		}
		wire := marshalFixtureResult(t, resumed)
		if bytes.Contains(wire, []byte(saved.Nonce)) {
			t.Fatal("refused resume exposed its private nonce")
		}
		hint := recoveryRefusalHint(resumed)
		if !strings.Contains(hint, "register") || !strings.Contains(hint, "adopt") ||
			strings.Contains(hint, bridgeCredentialValue) {
			t.Errorf("after the board rejected the pending nonce, the hint did not offer approved adoption: %q", hint)
		}

		const explicitName = "separate-explicit-mailbox"
		explicit := custodyFixtureCall(t, f, "register", map[string]any{
			"name": explicitName, "nonce": "synthetic-explicit-nonce", "kind": "persistent",
		})
		oldID, hasOld := explicit["agent_id"].(string)
		oldToken, hasToken := explicit["token"].(string)
		if !hasOld || !hasToken || recoverySeatsByName(t, f, explicitName) != 1 {
			t.Fatalf("could not establish the separate explicit mailbox: %q", recoveryRefusalHint(explicit))
		}
		assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{"token": oldToken}), true)
		const marker = "synthetic mail retained for an approved adoption"
		mail := f.direct(t, "send", map[string]any{
			"token": lead["token"], "to": oldID, "type": "notify", "body": marker,
		})
		assertCustodyCall(t, mail, true)
		afterExplicit := savedRecoveryCredential(t, f, name)
		if afterExplicit.Agent != "" || afterExplicit.Token != "" ||
			afterExplicit.Explicit[fmtNonceDigest(oldToken)] != oldID {
			t.Fatal("the saved reservation did not stay unconfirmed with a separate explicit seat")
		}
		withoutToken := custodyFixtureCall(t, f, "inbox", map[string]any{})
		wire = marshalFixtureResult(t, withoutToken)
		if bytes.Contains(wire, []byte(marker)) || bytes.Contains(wire, []byte(oldToken)) {
			t.Fatal("the cache granted mailbox access or returned the lost explicit token")
		}
		hint = recoveryRefusalHint(withoutToken)
		if !strings.Contains(hint, "register") || !strings.Contains(hint, "adopt") ||
			strings.Contains(hint, bridgeCredentialValue) {
			t.Errorf("omitting the explicit token fell back to the failed managed reservation: %q", hint)
		}

		const newName = "approved-recovery-worker"
		replacement := custodyFixtureCall(t, f, "register", map[string]any{"name": newName, "kind": "persistent"})
		if replacement["agent_id"] == nil || replacement["agent_id"] == oldID ||
			recoverySeatsByName(t, f, name) != 0 || recoverySeatsByName(t, f, newName) != 1 {
			t.Fatalf("the no-token fallback did not open one separate seat: %q", recoveryRefusalHint(replacement))
		}
		t.Logf("new-name registration without a token or nonce reached the board; explicit token in reply: %t",
			replacement["token"] != nil)
		withoutToken = custodyFixtureCall(t, f, "check_in", map[string]any{})
		if withoutToken["ok"] != true {
			t.Errorf("token-less check_in after the new-name registration: %q", recoveryRefusalHint(withoutToken))
		}
		// On the unchanged code, the fallback returns an explicit token.
		// Drive the existing approval with that token as a positive control.
		moved := approveCustodyAdoption(t, f, oldID, replacement["token"], lead["token"])
		if moved["state"] != "approved" || moved["messages"] != float64(1) {
			t.Fatal("the coordinator did not approve the custody fallback")
		}
		read := custodyFixtureCall(t, f, "read_mail", map[string]any{"msg_serial": mail["msg_serial"]})
		if !bytes.Contains(marshalFixtureResult(t, read), []byte(marker)) {
			t.Errorf("first token-less call after adoption did not reach the inherited mailbox: %q", recoveryRefusalHint(read))
		}
		if replacement["token"] != nil {
			read = f.call("read_mail", map[string]any{"token": replacement["token"], "msg_serial": mail["msg_serial"]})
		}
		if !bytes.Contains(marshalFixtureResult(t, read), []byte(marker)) {
			t.Fatal("approved adoption did not carry the original mail")
		}
	})

	t.Run("merge moves the saved nonce to the survivor", func(t *testing.T) {
		// Only the merge's external process observation is controlled. The
		// current admin preview, writer and managed stdio calls are real.
		const sourcePID = 87654
		f := newRefusedResumeFixture(t, absentRecoveryProcess(sourcePID))
		registered := custodyFixtureCall(t, f, "register", map[string]any{
			"name": "old-worker", "kind": "persistent", "pid": sourcePID,
		})
		source, ok := registered["agent_id"].(string)
		if !ok || registered["credential_mode"] != "bridge" {
			t.Fatal("source could not establish a managed mailbox")
		}
		saved := savedRecoveryCredential(t, f, "old-worker")
		admin := f.direct(t, "register", map[string]any{"name": "fixture-admin", "nonce": "synthetic-admin"})
		target := f.direct(t, "register", map[string]any{
			"name": "surviving-worker", "nonce": "synthetic-survivor", "kind": "persistent",
		})
		actor, actorOK := admin["agent_id"].(string)
		token, tokenOK := admin["token"].(string)
		survivor, survivorOK := target["agent_id"].(string)
		if !actorOK || !tokenOK || !survivorOK || survivor == source {
			t.Fatal("merge fixture did not set up two separate mailboxes and an admin")
		}
		if _, err := f.eng.GrantRoleByHuman(t.Context(), actor, core.RoleAdmin); err != nil {
			t.Fatal(err)
		}
		mail := f.direct(t, "send", map[string]any{
			"token": token, "to": source, "type": "notify", "body": "fixture mail kept through a merge",
		})
		assertCustodyCall(t, mail, true)
		assertCustodyCall(t, custodyFixtureCall(t, f, "sign_off", map[string]any{}), true)
		preview, err := f.eng.MergeAgents(t.Context(), token, source, survivor, engine.MergeOptions{DryRun: true})
		if err != nil {
			t.Fatal("preview the supported merge:", err)
		}
		fence, _ := preview["fence"].(string)
		if fence == "" {
			t.Fatal("merge preview did not provide a fence")
		}
		merged, err := f.eng.MergeAgents(t.Context(), token, source, survivor, engine.MergeOptions{Fence: fence})
		if err != nil || merged["into"] != survivor {
			t.Fatalf("could not actually merge the synthetic mailbox: %v", err)
		}
		resumed, board := captureRecoveryResume(t, f)
		if board.code != "" || board.agent != survivor {
			t.Fatalf("real board resume did not resolve to the survivor: code %q agent %q", board.code, board.agent)
		}
		if resumed["agent_id"] != survivor || resumed["credential_mode"] != "bridge" ||
			resumed["token"] != nil || resumed["nonce"] != nil {
			t.Errorf("bridge did not keep the board-confirmed survivor: %v", recoveryRefusalHint(resumed))
		}
		if bytes.Contains(marshalFixtureResult(t, resumed), []byte(saved.Nonce)) {
			t.Fatal("merge recovery exposed the saved nonce")
		}
		if resumed["agent_id"] == survivor {
			read := custodyFixtureCall(t, f, "read_mail", map[string]any{"msg_serial": mail["msg_serial"]})
			if !bytes.Contains(marshalFixtureResult(t, read), []byte("fixture mail kept through a merge")) {
				t.Fatal("the resumed managed mailbox lost the merged message")
			}
		}
	})
}

func newRefusedResumeFixture(t *testing.T, prober engine.Prober) *recoveryStdio {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioWithProber(t, "", "", true, prober)
	t.Setenv("HOME", f.dir)
	assertCustodyOpening(t, f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
	}), true)
	return f
}

type absentRecoveryProcess int

func (p absentRecoveryProcess) Alive(pid int) bool { return pid != int(p) }

func (p absentRecoveryProcess) ObservePID(pid int) (live, known bool) { return false, pid == int(p) }

func recoverySeatsByName(t *testing.T, f *recoveryStdio, name string) int {
	t.Helper()
	view, err := f.eng.Board(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	agents, ok := view["agents"].([]map[string]any)
	if !ok {
		t.Fatal("board did not return the agent roster")
	}
	count := 0
	for _, row := range agents {
		if row["name"] == name {
			count++
		}
	}
	return count
}

func savedRecoveryCredential(t *testing.T, f *recoveryStdio, name string) bridgeCredential {
	t.Helper()
	entries, err := readBridgeCredentialMap(filepath.Join(f.dir, scopedNonceStore))
	if err != nil {
		t.Fatal(err)
	}
	for key, entry := range entries {
		if !strings.HasPrefix(key, managedCredentialPrefix) {
			continue
		}
		var record bridgeCredential
		if json.Unmarshal([]byte(entry), &record) == nil && record.Name == name {
			return record
		}
	}
	t.Fatal("fixture did not find its saved bridge credential")
	return bridgeCredential{}
}

func captureRecoveryResume(t *testing.T, f *recoveryStdio) (map[string]any, recoveryResumeReply) {
	t.Helper()
	f.captureResume.Store(true)
	resumed := custodyFixtureCall(t, f, "resume", map[string]any{"nonce": bridgeCredentialValue})
	reply, ok := f.resumeReply.Load().(recoveryResumeReply)
	if !ok {
		t.Fatal("managed resume did not reach the real board")
	}
	return resumed, reply
}

func recoveryRefusalHint(result map[string]any) string {
	fault, _ := result["rpc_error"].(map[string]any)
	data, _ := fault["data"].(map[string]any)
	hint, _ := data["hint"].(string)
	return hint
}
