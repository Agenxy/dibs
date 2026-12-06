// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestAntigravityQuotaGroupsSeatsAndDefersTheirWakes(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	const secondSession = "01a10520-0000-7000-8000-000000000098"
	workerDB := writeAntigravityApprovalConversation(t, "(1,15,3)", false)
	secondDB := filepath.Join(filepath.Dir(workerDB), secondSession+".db")
	writeQuotaFixtureSQL(t, secondDB,
		"CREATE TABLE steps(idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, step_payload BLOB)")
	resetAt := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	quotaHint := "Antigravity reports that the model quota is exhausted. The reported quota reset is at " +
		wakeTime(resetAt) + "."
	quotaRow := quotaFixtureStep(resetAt)
	for _, db := range []string{workerDB, secondDB} {
		writeQuotaFixtureSQL(t, db, "INSERT INTO steps VALUES(2,17,3,X'"+hex.EncodeToString(quotaRow)+"')")
	}

	f := newBusyAntigravityFixture(t)
	second := contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpRegister, Name: "second", AgentKind: core.KindPersistent, SessionAlias: secondSession,
		Agent: &core.AgentInfo{Harness: antigravity.Client, HostID: f.e.HostID()},
	})["token"].(string)
	f.e.BindAntigravity(f.ctx, second, secondSession)
	contactReplayDo(t, f.e, f.ctx, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"second"}})

	send := func(to string) core.Result {
		t.Helper()
		return contactReplayDo(t, f.e, f.ctx, &core.Op{
			Kind: core.OpSendMessage, Token: f.sender, To: to, MsgType: core.MsgRequest, Body: "urgent review",
		})
	}
	worker := send("worker")["msg_serial"].(uint64)
	other := send("second")["msg_serial"].(uint64)
	select {
	case <-f.accepted:
		t.Fatal("known quota exhaustion still submitted a wake")
	case posted := <-f.posted:
		if text := fmt.Sprint(posted.Contact); !strings.Contains(text, "worker") ||
			!strings.Contains(text, "second") || !strings.Contains(text, quotaHint) {
			t.Fatalf("quota contact did not name both seats and the reset: %v", posted.Contact)
		}
	case <-t.Context().Done():
		t.Fatal("test stopped before quota contact")
	case <-time.After(5 * time.Second):
		t.Fatal("quota contact was not posted")
	}
	waitWakeDone(t, f.e, "worker")
	waitWakeDone(t, f.e, "second")
	inbox, err := f.e.Inbox(f.ctx, f.sender)
	if err != nil {
		t.Fatal(err)
	}
	updates, _ := inbox["agent_updates"].([]string)
	if !strings.Contains(strings.Join(updates, "\n"), quotaHint) {
		t.Fatalf("coordinator inbox did not show the quota reset time: %v", updates)
	}
	board, err := f.e.Board(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	alerts, _ := board["contact_alerts"].([]contactAlertView)
	if len(alerts) != 1 || alerts[0].FailureHint != quotaHint {
		t.Fatalf("board contact alert did not show the quota reset time: %+v", alerts)
	}
	if len(f.accepted) != 0 {
		t.Fatal("known quota exhaustion still submitted a wake")
	}
	result := send("second")
	view, _ := result["antigravity_wake"].(core.Result)
	if view["route"] != antigravityRoute || view["outcome"] != "model_quota_exhausted" ||
		view["retry_after"] != resetAt {
		t.Fatalf("send lost the blocked model evidence: %v", result)
	}
	for _, agent := range []string{"second", "worker"} {
		diag, err := f.e.DiagnoseWake(f.ctx, f.sender, agent)
		if err != nil || !strings.Contains(fmt.Sprint(diag["antigravity_wake"]), "model_quota_exhausted") {
			t.Fatalf("diagnose_wake lost %s quota evidence: %v / %v", agent, diag, err)
		}
	}
	if _, err := f.e.query(f.ctx, func() core.Result {
		left, right := f.e.state.Messages[worker], f.e.state.Messages[other]
		contact := f.e.state.Contacts[left.ContactEscalatedAt]
		if left.State != core.MsgStatePending || right.State != core.MsgStatePending ||
			contact == nil || right.ContactEscalatedAt != contact.Serial || len(f.e.state.Contacts) != 1 {
			return core.Result{"error": fmt.Errorf("the quota episode failed to group unread messages")}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expired := quotaFixtureStep(time.Now().UTC().Add(-time.Minute))
	writeQuotaFixtureSQL(t, secondDB, "UPDATE steps SET step_payload=X'"+hex.EncodeToString(expired)+"' WHERE idx=2")
	send("second")
	select {
	case <-f.accepted:
	case <-time.After(5 * time.Second):
		t.Fatal("a new event could not deliver after the quota reset expired")
	}
	waitWakeDone(t, f.e, "second")
}

func writeQuotaFixtureSQL(t *testing.T, db, statement string) {
	t.Helper()
	cmd := procexec.Command(t.Context(), "/usr/bin/sqlite3", "-init", os.DevNull, db, statement)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("set up quota journal: %v: %s", err, out)
	}
}

func TestAntigravityHeldQuotaAllowsOneNewMailAttempt(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	db := writeAntigravityApprovalConversation(t, "(1,15,3)", false)
	now := time.Now().UTC()
	reset := now.Add(48 * time.Hour).Truncate(time.Second)
	insertQuotaFixture(t, db, 2, now.Add(-2*time.Hour), reset)
	f := newBusyAntigravityFixture(t)
	send := func() {
		t.Helper()
		contactReplayDo(t, f.e, f.ctx, &core.Op{
			Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "new work",
		})
		awaitQuotaWakeDecision(t, f)
	}
	send()
	diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	if err != nil || !strings.Contains(fmt.Sprint(diag["antigravity_wake"]), "model_quota_exhausted") ||
		len(f.accepted) != 0 {
		t.Fatalf("setup did not establish a quota hold: %v / %v", diag, err)
	}
	send()
	if len(f.accepted) != 1 {
		t.Fatalf("eligible new mail submitted %d recovery wakes, want one", len(f.accepted))
	}
	send()
	if len(f.accepted) != 1 {
		t.Fatal("another arrival during the interval submitted a second recovery wake")
	}
	freshReset := reset.Add(time.Hour)
	insertQuotaFixture(t, db, 3, time.Now().UTC(), freshReset)
	send()
	diag, err = f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	model, _ := diag["antigravity_wake"].(core.Result)
	if err != nil || model["outcome"] != "model_quota_exhausted" || model["retry_after"] != freshReset ||
		len(f.accepted) != 1 {
		t.Fatalf("fresh quota evidence did not rearm the hold: %v / %v, %d wakes", model, err, len(f.accepted))
	}
}

func awaitQuotaWakeDecision(t *testing.T, f busyAntigravityFixture) {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		r, err := f.e.query(ctx, func() core.Result {
			return core.Result{"pending": f.e.wakeBursts["worker"] != nil}
		})
		if err != nil {
			t.Fatal(err)
		}
		if r["pending"] == false {
			waitWakeDone(t, f.e, "worker")
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatal("the new mail's wake decision did not finish")
		}
	}
}

func TestCoordinatorAntigravityQuotaOverrideWakesOnceAndRecordsActor(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	db := writeAntigravityApprovalConversation(t, "(1,15,3)", false)
	now := time.Now().UTC()
	insertQuotaFixture(t, db, 2, now, now.Add(48*time.Hour))
	f := newBusyAntigravityFixture(t)
	contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "blocked work",
	})
	awaitQuotaWakeDecision(t, f)
	diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	if err != nil || !strings.Contains(fmt.Sprint(diag["antigravity_wake"]), "model_quota_exhausted") ||
		len(f.accepted) != 0 {
		t.Fatalf("setup did not establish a quota hold: %v / %v", diag, err)
	}
	type quotaOverride interface {
		RetryAntigravityQuota(context.Context, string, string) (core.Result, error)
	}
	override, ok := any(f.e).(quotaOverride)
	if !ok {
		t.Fatal("coordinator quota override is unavailable")
	}
	_, err = override.RetryAntigravityQuota(f.ctx, f.worker, "worker")
	if !errors.Is(err, core.ErrNotCoordinator) {
		t.Fatalf("member override should be refused: %v", err)
	}
	result, err := override.RetryAntigravityQuota(f.ctx, f.sender, "worker")
	if err != nil || result["wake_scheduled"] != true {
		t.Fatalf("coordinator override did not schedule the wake: %v / %v", result, err)
	}
	awaitQuotaWakeDecision(t, f)
	if _, err := override.RetryAntigravityQuota(f.ctx, f.sender, "worker"); err == nil {
		t.Fatal("repeating an override on the same quota row scheduled another wake")
	}
	if len(f.accepted) != 1 {
		t.Fatalf("quota override submitted %d wakes, want one", len(f.accepted))
	}
	record, err := f.e.query(f.ctx, func() core.Result {
		var count int
		var actor, target string
		for _, op := range f.e.led.(*memLedger).ops {
			if op.Kind == "antigravity_quota_retry" {
				count++
				actor, target = op.AgentID, op.To
			}
		}
		return core.Result{"count": count, "actor": actor, "target": target}
	})
	if err != nil || record["count"] != 1 || record["actor"] != "sender" || record["target"] != "worker" {
		t.Fatalf("ledger did not record exactly one authorized override: %v / %v", record, err)
	}
	restored := replayed(t, f.ctx, f.e, f.e.led.(*memLedger))
	attempt := restored.Agents["worker"].AntigravityQuotaAttempt
	if attempt == nil || attempt.Actor != "sender" || attempt.Step != 2 || !attempt.FailedAt.Equal(now) ||
		attempt.Serial != result["retry_serial"] || attempt.Binding != restored.Agents["worker"].AntigravityBindingSerial ||
		!slices.Contains(restored.RequiredFeatures, core.FeatureAntigravityQuotaRetry) {
		t.Fatalf("replay lost the actor, failure or binding of the quota retry: %+v", attempt)
	}
}

func TestAntigravityQuotaRecoveryFromAuthenticatedContact(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	db := writeAntigravityApprovalConversation(t, "(1,15,3)", false)
	reset := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Second)
	// A legacy quota row has no model error timestamp. The first observation
	// still establishes that the subsequent authenticated call is newer.
	writeQuotaFixtureSQL(t, db, "INSERT INTO steps VALUES(2,17,3,X'"+hex.EncodeToString(quotaFixtureStep(reset))+"')")
	f := newBusyAntigravityFixture(t)
	send := func() core.Result {
		t.Helper()
		result := contactReplayDo(t, f.e, f.ctx, &core.Op{
			Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "new work",
		})
		awaitQuotaWakeDecision(t, f)
		return result
	}
	send()
	senderDiag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	if err != nil || senderDiag["antigravity_wake"] == nil || len(f.accepted) != 0 {
		t.Fatalf("setup did not establish a quota hold: %v / %v", senderDiag, err)
	}
	// Observation from even the target's own token does not count as model activity.
	if r, err := f.e.ObserveInbox(f.ctx, f.worker); err != nil || r["error"] != nil {
		t.Fatalf("target observational call failed: %v / %v", r, err)
	}
	if diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker"); err != nil || diag["antigravity_wake"] == nil {
		t.Fatalf("observational call lost the hold: %v / %v", diag, err)
	}
	if r, err := f.e.Inbox(f.ctx, f.worker); err != nil || r["error"] != nil {
		t.Fatalf("target authenticated call failed: %v / %v", r, err)
	}
	if r := send(); r["antigravity_wake"] != nil || len(f.accepted) != 1 {
		t.Fatalf("authenticated activity did not restore normal wake: %v, %d wake(s)", r, len(f.accepted))
	}
	insertQuotaFixture(t, db, 3, time.Now().UTC(), reset.Add(time.Hour))
	send()
	diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	if err != nil || diag["antigravity_wake"] == nil || len(f.accepted) != 1 {
		t.Fatalf("later quota failure did not rearm the hold: %v / %v, %d wake(s)", diag, err, len(f.accepted))
	}
}

func TestAntigravityQuotaRecoveryFromLaterJournalProgress(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	for _, tc := range []struct {
		name, nextStep string
		wantHold       bool
	}{
		{"queued", "(3,15,11)", true},
		{"generating", "(3,15,8)", false},
		{"completed", "(3,15,3)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := writeAntigravityApprovalConversation(t, "(1,15,3)", false)
			now := time.Now().UTC()
			insertQuotaFixture(t, db, 2, now, now.Add(48*time.Hour))
			f := newBusyAntigravityFixture(t)
			send := func() {
				t.Helper()
				contactReplayDo(t, f.e, f.ctx, &core.Op{
					Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "new work",
				})
				awaitQuotaWakeDecision(t, f)
			}
			send()
			diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
			if err != nil || diag["antigravity_wake"] == nil || len(f.accepted) != 0 {
				t.Fatalf("setup did not establish a quota hold: %v / %v", diag, err)
			}
			writeQuotaFixtureSQL(t, db, "INSERT INTO steps(idx,step_type,status) VALUES "+tc.nextStep)
			send()
			diag, err = f.e.DiagnoseWake(f.ctx, f.sender, "worker")
			if err != nil || (diag["antigravity_wake"] != nil) != tc.wantHold {
				t.Fatalf("after %s, hold wanted %t: %v / %v", tc.name, tc.wantHold, diag, err)
			}
		})
	}
}

func insertQuotaFixture(t *testing.T, db string, index int, failedAt, reset time.Time) {
	t.Helper()
	stamp := binary.AppendUvarint([]byte{1 << 3}, uint64(failedAt.Unix()))
	stamp = binary.AppendUvarint(append(stamp, 2<<3), uint64(failedAt.Nanosecond()))
	payload := append(quotaFixtureStep(reset), modelFixtureText(5, modelFixtureText(1, stamp))...)
	writeQuotaFixtureSQL(t, db, fmt.Sprintf("INSERT INTO steps VALUES(%d,17,3,X'%s')", index, hex.EncodeToString(payload)))
}

func TestAntigravityModelRetryWaitAndFinalFailure(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	db := writeAntigravityApprovalConversation(t, "(1,15,3)", false)
	f := newBusyAntigravityFixture(t)
	first := f.send(t, "request behind the model retry")
	appendError := func(index int, diagnostic string, final bool) {
		t.Helper()
		now := time.Now()
		stamp := binary.AppendUvarint([]byte{1 << 3}, uint64(now.Unix()))
		stamp = binary.AppendUvarint(append(stamp, 2<<3), uint64(now.Nanosecond()))
		metadata := modelFixtureText(5, modelFixtureText(1, stamp))
		outcome := modelFixtureText(3, modelFixtureText(2, []byte(diagnostic)))
		if final {
			outcome = append(outcome, 5<<3, 1)
		}
		failure := modelFixtureText(24, outcome)
		step := append(append([]byte{1 << 3, 17, 4 << 3, 5}, metadata...), failure...)
		statement := fmt.Sprintf("INSERT INTO steps VALUES(%d,17,5,X'%s')", index, hex.EncodeToString(step))
		writeQuotaFixtureSQL(t, db, statement)
	}
	appendError(2, "API error (attempt 7): transport error (Unavailable, HTTP 503): No capacity available for model", false)
	contactReplayDo(t, f.e, f.ctx, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "worker", MsgType: core.MsgRequest, Body: "another request",
	})
	deferral := waitForModelRetry(t, f)
	waitWakeDone(t, f.e, "worker")
	if len(f.accepted) != 0 || len(f.posted) != 0 {
		t.Fatal("an automatic retry caused another app input or a page")
	}
	appendError(3, "UNAVAILABLE (code 503): No capacity available for model", true)
	f.recheck(t, deferral)
	select {
	case posted := <-f.posted:
		if posted.Contact == nil || posted.Contact.Message != first ||
			!strings.Contains(posted.Contact.OpenHint, "model was unavailable after its retries") {
			t.Fatalf("contact described the wrong failure: %v", posted.Contact)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the final model failure did not produce an actionable contact")
	}
}

func waitForModelRetry(t *testing.T, f busyAntigravityFixture) core.Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		deferral, err := f.e.query(ctx, func() core.Result {
			return f.e.antigravityAccepted["worker"].diagnostic()
		})
		if err != nil {
			t.Fatal(err)
		}
		if deferral["reason"] == "the model is retrying" {
			return deferral
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the automatic retry was not observed: %v", deferral)
		case <-tick.C:
		}
	}
}

// The measured Antigravity 2.38 error uses field 24.3 for the RPC error.
// Keep the structured reason and retry fields and use a test-relative reset.
func quotaFixtureStep(reset time.Time) []byte {
	cause := []byte{7 << 3, 0xad, 0x03} // HTTP 429
	cause = append(cause, modelFixtureText(10, []byte(`{"@type":"type.googleapis.com/google.rpc.ErrorInfo",`+
		`"domain":"cloudcode-pa.googleapis.com","reason":"QUOTA_EXHAUSTED","metadata":{"quotaResetTimeStamp":"`+
		reset.Format(time.RFC3339)+`"}}`))...)
	cause = append(cause, modelFixtureText(10, []byte(`{"@type":"type.googleapis.com/google.rpc.RetryInfo","retryDelay":"3600s"}`))...)
	outcome := append(modelFixtureText(3, cause), 5<<3, 1)
	return append([]byte{1 << 3, 17, 4 << 3, 3}, modelFixtureText(24, outcome)...)
}

func modelFixtureText(field uint64, value []byte) []byte {
	header := binary.AppendUvarint(nil, field<<3|2)
	return append(binary.AppendUvarint(header, uint64(len(value))), value...)
}
