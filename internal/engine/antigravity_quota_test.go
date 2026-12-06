// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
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
