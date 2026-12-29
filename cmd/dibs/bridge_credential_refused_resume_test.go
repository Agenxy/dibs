// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
		f.dropBeforeResume.Store(true)
		if missing := custodyFixtureCall(t, f, "resume", map[string]any{"nonce": bridgeCredentialValue}); missing["rpc_error"] == nil {
			t.Fatal("fixture did not lose the resume before board contact")
		}
		unconfirmed := savedRecoveryCredential(t, f, name)
		if unconfirmed.NonceRejected || unconfirmed.ResumeID == "" || unconfirmed.Nonce != saved.Nonce {
			t.Fatal("the missing board reply was treated as a definitive nonce refusal")
		}
		resumed, board := captureRecoveryResume(t, f)
		if board.code != "E_BAD_NONCE" || board.agent != "" {
			t.Fatalf("real board reply for the unregistered nonce had code %q and agent %q", board.code, board.agent)
		}
		if board.message != "unknown nonce" {
			t.Fatalf("the board no longer identifies the definitive unknown nonce: %q", board.message)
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
		f.drop.Store(true)
		uncertain := custodyFixtureCall(t, f, "register", map[string]any{"name": newName, "kind": "persistent"})
		count := recoverySeatsByName(t, f, newName)
		dropped, _ := f.droppedRegister.Load().(recoveryResumeReply)
		if uncertain["rpc_error"] == nil || count != 1 || dropped.agent == "" {
			t.Fatalf("lost replacement reply: %d seats, board code %q, board agent %q, bridge hint %q",
				count, dropped.code, dropped.agent, recoveryRefusalHint(uncertain))
		}
		staged := savedRecoveryCredential(t, f, name)
		if !staged.NonceRejected || staged.Nonce != saved.Nonce || staged.Replacement == nil ||
			staged.Replacement.Name != newName || staged.Agent != "" || staged.Token != "" {
			t.Fatal("a lost reply replaced the old binding before the board was confirmed")
		}
		f.restart()
		initializeRefusedResumeBridge(t, f)
		beforeChange := f.forwardedRegisters.Load()
		const alternate = "corrected-after-replacement-retry"
		wrongName := custodyFixtureCall(t, f, "register", map[string]any{"name": alternate, "kind": "persistent"})
		if wrongName["rpc_error"] == nil || f.forwardedRegisters.Load() != beforeChange ||
			recoverySeatsByName(t, f, alternate) != 0 {
			t.Fatal("an uncertain reply alone allowed changing the staged name")
		}
		badRetry := custodyFixtureCall(t, f, "register", map[string]any{"name": newName, "kind": "invalid"})
		if !bytes.Contains(marshalFixtureResult(t, badRetry), []byte("unknown agent kind")) {
			t.Fatal("fixture did not exercise a definitive refusal after the lost registration reply")
		}
		replacement := custodyFixtureCall(t, f, "register", map[string]any{"name": alternate, "kind": "persistent"})
		if replacement["agent_id"] != dropped.agent || replacement["agent_id"] == oldID || replacement["token"] != nil ||
			replacement["nonce"] != nil || replacement["credential_mode"] != "bridge" ||
			recoverySeatsByName(t, f, newName) != 0 || recoverySeatsByName(t, f, alternate) != 1 {
			t.Fatalf("the replacement retry did not bind the same single new seat: %q", recoveryRefusalHint(replacement))
		}
		if hint, _ := replacement["credential_hint"].(string); !strings.Contains(hint, "after adoption is approved, call check_in") {
			t.Fatal("the registration receipt omitted the post-adoption check-in")
		}
		replaced := savedRecoveryCredential(t, f, alternate)
		if replaced.NonceRejected || replaced.Replacement != nil || replaced.ResumeID != "" ||
			replaced.Nonce != staged.Replacement.Nonce {
			t.Fatal("the confirmed registration did not retire the rejected reservation")
		}
		withoutToken = custodyFixtureCall(t, f, "check_in", map[string]any{})
		if withoutToken["ok"] != true {
			t.Errorf("token-less check_in after the new-name registration: %q", recoveryRefusalHint(withoutToken))
		}
		moved := approveCustodyAdoption(t, f, oldID, nil, lead["token"])
		if moved["state"] != "approved" || moved["messages"] != float64(1) {
			t.Fatal("the coordinator did not approve the custody fallback")
		}
		read := custodyFixtureCall(t, f, "read_mail", map[string]any{"msg_serial": mail["msg_serial"]})
		if !bytes.Contains(marshalFixtureResult(t, read), []byte(marker)) {
			t.Errorf("first token-less call after adoption did not reach the inherited mailbox: %q", recoveryRefusalHint(read))
		}
		f.restart()
		initializeRefusedResumeBridge(t, f)
		read = custodyFixtureCall(t, f, "read_mail", map[string]any{"msg_serial": mail["msg_serial"]})
		if !bytes.Contains(marshalFixtureResult(t, read), []byte(marker)) {
			t.Fatal("approved adoption did not carry the original mail")
		}
	})

	t.Run("merge moves the saved nonce to the survivor", func(t *testing.T) { verifyResumeAfterMerge(t, false, "") })
	t.Run("older server does not prove the merge", func(t *testing.T) { verifyResumeAfterMerge(t, true, "") })
	t.Run("older bridge refuses to switch even when the server proves the merge", func(t *testing.T) {
		binary := os.Getenv("DIBS_TEST_LEGACY_MAILBOX_BRIDGE")
		if binary == "" {
			t.Skip("set DIBS_TEST_LEGACY_MAILBOX_BRIDGE to a pre-fix CLI test binary")
		}
		verifyResumeAfterMerge(t, false, binary)
	})
}

func TestRefusedMailboxReplacementCanCorrectRejectedName(t *testing.T) {
	f := newRefusedResumeFixture(t, nil)
	original := refuseFixtureMailbox(t, f)
	tooLong := strings.Repeat("x", core.DefaultLimits().MaxNameBytes+1)
	f.dropBeforeRegister.Store(true)
	lost := custodyFixtureCall(t, f, "register", map[string]any{"name": tooLong, "kind": "persistent"})
	if lost["rpc_error"] == nil || recoverySeatsByName(t, f, tooLong) != 0 {
		t.Fatal("fixture did not lose the invalid register before board contact")
	}
	rejected := custodyFixtureCall(t, f, "register", map[string]any{"name": tooLong, "kind": "persistent"})
	if !bytes.Contains(marshalFixtureResult(t, rejected), []byte("name exceeds")) ||
		recoverySeatsByName(t, f, tooLong) != 0 {
		t.Fatal("the real board did not reject the replacement name before creating an agent")
	}
	staged := savedRecoveryCredential(t, f, original.Name)
	scope, _ := f.registerScope.Load().(string)
	if staged.Replacement == nil || staged.Replacement.Nonce == "" || staged.Nonce != original.Nonce || scope == "" {
		t.Fatal("the refused attempt did not keep its original binding and staged nonce")
	}
	const corrected = "corrected-replacement"
	accepted := custodyFixtureCall(t, f, "register", map[string]any{"name": corrected, "kind": "persistent"})
	if accepted["credential_mode"] != "bridge" || accepted["token"] != nil || accepted["nonce"] != nil ||
		recoverySeatsByName(t, f, corrected) != 1 || recoverySeatsByName(t, f, tooLong) != 0 {
		t.Fatalf("valid replacement name did not create exactly one managed seat: %q", recoveryRefusalHint(accepted))
	}
	if got := savedRecoveryCredential(t, f, corrected); got.Nonce != staged.Replacement.Nonce ||
		f.registerScope.Load() != scope {
		t.Fatal("a corrected name changed the recovery nonce or registration scope")
	}
	assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{}), true)

	// The board resolves the same nonce even with another name and scope.
	// It revises the existing label on that same stable identity.
	const repeatedName = "different-name-with-already-used-nonce"
	repeated := f.direct(t, "register", map[string]any{
		"name": repeatedName, "nonce": staged.Replacement.Nonce, "session_id": scope + "-retry", "kind": "persistent",
	})
	if repeated["agent_id"] != accepted["agent_id"] || recoverySeatsByName(t, f, corrected) != 0 ||
		recoverySeatsByName(t, f, repeatedName) != 1 {
		t.Fatalf("board did not update the original seat for the same nonce: code %q", repeated["code"])
	}
}

func TestRefusedMailboxReplacementRequiresPrimaryBridge(t *testing.T) {
	f := newRefusedResumeFixture(t, nil)
	original := refuseFixtureMailbox(t, f)
	folder := principalDirectory(f.dir)
	lane, ok := readPrincipalLane(filepath.Join(folder, "lane-"+recoveryFixtureThread), recoveryFixtureThread)
	if !ok {
		t.Fatal("the primary bridge did not own the qualified lane")
	}

	child := map[string]any{"name": "fixture-child", "kind": "persistent"}
	if len(stampPrincipalInput(folder, recoveryFixtureThread, lane, "register", "synthetic-child", child, time.Now())) == 0 {
		t.Fatal("fixture could not issue a qualified child receipt")
	}
	if got := f.call("register", child); got["credential_mode"] == "bridge" {
		t.Fatal("a subagent registered into the primary custody slot")
	}
	assertRejectedMailboxUnchanged(t, f, original)

	primaryExchange, primaryCall := f.exchange, f.call
	closeOther := f.startBridge(t, "", "", true)
	defer func() {
		closeOther()
		f.exchange, f.call = primaryExchange, primaryCall
	}()
	f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
	})
	second := map[string]any{"name": "fixture-second-bridge", "kind": "persistent"}
	if len(stampPrincipalInput(folder, recoveryFixtureThread, lane, "register", "", second, time.Now())) == 0 {
		t.Fatal("fixture could not issue a receipt for the primary bridge")
	}
	if got := f.call("register", second); got["credential_mode"] == "bridge" {
		t.Fatal("a second bridge used a receipt addressed to the primary lane")
	}
	assertRejectedMailboxUnchanged(t, f, original)
}

func assertRejectedMailboxUnchanged(t *testing.T, f *recoveryStdio, original bridgeCredential) {
	t.Helper()
	after := savedRecoveryCredential(t, f, original.Name)
	if !after.NonceRejected || after.Replacement != nil || after.ResumeID != original.ResumeID ||
		after.Agent != original.Agent || after.Nonce != original.Nonce || after.Token != original.Token {
		t.Fatal("another caller changed the primary recovery binding")
	}
}

func refuseFixtureMailbox(t *testing.T, f *recoveryStdio) bridgeCredential {
	t.Helper()
	const name = "unconfirmed-wake-fixture"
	f.dropBeforeRegister.Store(true)
	if lost := custodyFixtureCall(t, f, "register", map[string]any{"name": name}); lost["rpc_error"] == nil {
		t.Fatal("fixture register was not lost before the board")
	}
	_, board := captureRecoveryResume(t, f)
	saved := savedRecoveryCredential(t, f, name)
	if board.code != "E_BAD_NONCE" || !saved.NonceRejected || saved.ResumeID == "" || saved.Agent != "" {
		t.Fatal("fixture did not record the refused recovery")
	}
	return saved
}

func TestRefusedMailboxReplacementWakeFollowsAuthenticatedSession(t *testing.T) {
	f := newRefusedResumeFixture(t, nil)
	f.wakeSocket = sockPath(t)
	lines := listenLines(t, f.wakeSocket)
	config := filepath.Join(f.dir, "dibs.toml")
	raw, err := os.ReadFile(config)
	if err != nil || !bytes.Contains(raw, []byte("sockets = false")) {
		t.Fatal("fixture did not start with socket wakes disabled")
	}
	if err := os.WriteFile(config, bytes.Replace(raw, []byte("sockets = false"), []byte("sockets = true"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	f.restart()
	initializeRefusedResumeBridge(t, f)
	refuseFixtureMailbox(t, f)

	lead := f.direct(t, "register", map[string]any{"name": "wake-coordinator", "nonce": "synthetic-wake-coordinator"})
	leadID, ok := lead["agent_id"].(string)
	if !ok || lead["token"] == nil {
		t.Fatal("fixture did not register a coordinator")
	}
	if _, err := f.eng.GrantRoleByHuman(t.Context(), leadID, core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	assertCustodyCall(t, f.direct(t, "check_in", map[string]any{"token": lead["token"]}), true)

	const oldName, newName = "wake-explicit-mailbox", "wake-replacement-mailbox"
	old := custodyFixtureCall(t, f, "register", map[string]any{"name": oldName, "nonce": "synthetic-wake-explicit"})
	oldID, ok := old["agent_id"].(string)
	oldToken, hasToken := old["token"].(string)
	if !ok || !hasToken {
		t.Fatal("fixture did not establish the former explicit mailbox")
	}
	assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{"token": oldToken}), true)
	waitRecoverySelfWake(t, f, oldID)

	heir := custodyFixtureCall(t, f, "register", map[string]any{"name": newName, "kind": "persistent"})
	heirID, ok := heir["agent_id"].(string)
	if !ok || heir["credential_mode"] != "bridge" || heir["token"] != nil {
		t.Fatal("fixture did not establish the new managed mailbox")
	}
	heirToken := savedRecoveryCredential(t, f, newName).Token
	waitRecoverySelfWake(t, f, heirID)

	assertRecoveryWakeStanding(t, f, oldToken, heirToken, false)
	sendRecoveryQuestion(t, f, lead["token"], oldID, "old-owner wake before adoption")
	expectOneRecoveryWake(t, lines, "old-owner wake before adoption")
	sendRecoveryQuestion(t, f, lead["token"], heirID, "replacement waits for its session")
	// The core's exclusive session holder is unchanged. The verified native
	// caller nevertheless opened this replacement through its own bridge,
	// so its separately authenticated companion route reaches that caller.
	expectOneRecoveryWake(t, lines, "replacement waits for its session")

	moved := approveCustodyAdoption(t, f, oldID, nil, lead["token"])
	if moved["state"] != "approved" || moved["messages"] != float64(1) ||
		recoverySeatsByName(t, f, oldName) != 1 || recoverySeatsByName(t, f, newName) != 1 {
		t.Fatal("adoption did not move the mail while retaining both seats")
	}
	assertRecoveryWakeStanding(t, f, oldToken, heirToken, false)
	sendRecoveryQuestion(t, f, lead["token"], heirID, "approved replacement still waits for its session")
	expectOneRecoveryWake(t, lines, "approved replacement still waits for its session")

	// Adoption moves mail. An ordinary authenticated check-in claims the
	// now-stale holder's thread through the existing session admission.
	checkpoint := custodyFixtureCall(t, f, "check_in", map[string]any{})
	assertCustodyCall(t, checkpoint, true)
	expectAdoptionCheckInHint(t, string(marshalFixtureResult(t, checkpoint["agent_updates"])))
	assertRecoveryWakeStanding(t, f, oldToken, heirToken, true)
	// It now owns the primary UUID, so ordinary primary busy suppression
	// correctly applies. Finish the actual turn (including a possible Stop
	// mail continuation) before testing the next idle arrival. No state or
	// socket-eligibility setter substitutes for these production hooks.
	var finished map[string]any
	for range 2 {
		finished = f.direct(t, "hook_poll", map[string]any{"session_id": recoveryFixtureThread, "event": "Stop"})
	}
	if finished["decision"] == "block" {
		t.Fatal("setup: replacement's turn did not finish")
	}
	sendRecoveryQuestion(t, f, lead["token"], heirID, "new-owner wake after check-in")
	expectOneRecoveryWake(t, lines, "new-owner wake after check-in")
}

func sendRecoveryQuestion(t *testing.T, f *recoveryStdio, token any, id, body string) {
	t.Helper()
	assertCustodyCall(t, f.direct(t, "send", map[string]any{
		"token": token, "to": id, "type": "question", "body": body,
	}), true)
}

func expectOneRecoveryWake(t *testing.T, lines <-chan string, body string) {
	t.Helper()
	got := collect(lines, 3, 1600*time.Millisecond)
	if len(got) != 2 || !strings.Contains(got[0], `"type":"auth"`) ||
		!strings.Contains(got[1], `"type":"user"`) || !strings.Contains(got[1], body) {
		t.Fatalf("wanted one authenticated socket notice for %q; got %d frames", body, len(got))
	}
}

func assertRecoveryWakeStanding(t *testing.T, f *recoveryStdio, old, heir string, moved bool) {
	t.Helper()
	oldLive, oldHolds := f.eng.StreamStanding(t.Context(), old, recoveryFixtureThread)
	heirLive, heirHolds := f.eng.StreamStanding(t.Context(), heir, recoveryFixtureThread)
	if !oldLive || !heirLive || oldHolds == moved || heirHolds != moved {
		t.Fatalf("wrong wake standing: previous live/held %t/%t, replacement %t/%t, moved %t",
			oldLive, oldHolds, heirLive, heirHolds, moved)
	}
}

func waitRecoverySelfWake(t *testing.T, f *recoveryStdio, id string) {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(4 * time.Second)
	for {
		if live, session := f.eng.SelfWaking(id); live && session == recoveryFixtureThread {
			return
		}
		select {
		case <-ticker.C:
		case <-deadline:
			t.Fatal("the real bridge did not attach an inbox wake stream")
		}
	}
}

func verifyResumeAfterMerge(t *testing.T, oldServer bool, oldBridge string) {
	t.Helper()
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
	if oldBridge != "" {
		f.bridgeTestBinary = oldBridge
		f.restart()
		initializeRefusedResumeBridge(t, f)
	}
	f.stripResumeMerge.Store(oldServer)
	resumed, board := captureRecoveryResume(t, f)
	if board.code != "" || board.agent != survivor {
		t.Fatalf("real board resume did not resolve to the survivor: code %q agent %q", board.code, board.agent)
	}
	if oldServer || oldBridge != "" {
		if resumed["agent_id"] != nil || resumed["rpc_error"] == nil {
			t.Fatal("mixed versions changed the managed mailbox")
		}
		if oldServer && !strings.Contains(recoveryRefusalHint(resumed), "coordinator") {
			t.Fatal("missing merge proof did not give an actionable hint")
		}
		if after := savedRecoveryCredential(t, f, "old-worker"); after.Agent != source || after.Nonce != saved.Nonce {
			t.Fatal("mixed versions committed a different seat")
		}
		if oldServer {
			hint := recoveryRefusalHint(resumed)
			if !strings.Contains(hint, "register") || !strings.Contains(hint, "explicit token") ||
				!strings.Contains(hint, survivor) {
				t.Fatalf("no actionable fallback for the older server's unproved merge: %q", hint)
			}
			explicit := custodyFixtureCall(t, f, "register", map[string]any{"name": "merge-fallback-worker"})
			if explicit["agent_id"] == nil || explicit["agent_id"] == survivor || explicit["token"] == nil {
				t.Fatal("the older-server fallback could not obtain an independent explicit seat")
			}
			assertCustodyCall(t, custodyFixtureCall(t, f, "check_in", map[string]any{"token": explicit["token"]}), true)
		}
		return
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
}

func newRefusedResumeFixture(t *testing.T, prober engine.Prober) *recoveryStdio {
	t.Helper()
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	f := newRecoveryStdioWithProber(t, "", "", true, prober)
	t.Setenv("HOME", f.dir)
	initializeRefusedResumeBridge(t, f)
	return f
}

func initializeRefusedResumeBridge(t *testing.T, f *recoveryStdio) {
	t.Helper()
	assertCustodyOpening(t, f.exchange("initialize", map[string]any{
		"protocolVersion": "2025-11-25",
		"clientInfo":      map[string]any{"name": "claude-code", "version": "2.1.353"},
	}), true)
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
