// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"os"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestAntigravityApprovalPostsOncePerWaitingStep(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	writeAntigravityApprovalConversation(t, "(747,132,9),(748,132,1)", false)
	f := newBusyAntigravityFixture(t)
	first := f.send(t, "first request behind the approval")
	second := f.send(t, "second request behind the approval")
	posted := f.requireApprovalPost(t, first)
	f.ageApprovalPost(t, posted, 11*time.Minute)

	// The existing route reconsiders previously accepted mail on a later
	// delivery. The third request drives that route for the second source.
	f.send(t, "trigger delivery of the second accepted request")
	result, err := f.e.query(f.ctx, func() core.Result {
		return core.Result{
			"serial": f.e.state.Messages[second].ContactEscalatedAt,
			"count":  f.e.state.Contacts[posted].Count,
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if duplicate, _ := result["serial"].(uint64); duplicate != posted {
		if duplicate != 0 {
			f.requireApprovalPost(t, second)
		}
		t.Fatalf("same WAITING step must keep contact %d, got %d for the second message", posted, duplicate)
	}
	if result["count"] != 2 {
		t.Fatalf("existing contact count = %v, want 2", result["count"])
	}
	select {
	case duplicate := <-f.posted:
		t.Fatalf("posted duplicate contact %d for the same WAITING step", duplicate.Serial)
	default:
	}
}

func TestAntigravityApprovalRearmsForChangedOrLongWaitingStep(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	for _, tc := range []struct {
		name string
		sql  string
		age  time.Duration
		step uint64
	}{
		{"new step", "INSERT INTO steps(idx, step_type, status) VALUES (749,132,9)", time.Minute, 749},
		{"daily reminder", "", 25 * time.Hour, 747},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := writeAntigravityApprovalConversation(t, "(747,132,9),(748,132,1)", false)
			f := newBusyAntigravityFixture(t)
			first := f.send(t, "first blocked message")
			second := f.send(t, "another blocked message")
			initial := f.requireApprovalPost(t, first)
			f.ageApprovalPost(t, initial, tc.age)
			if tc.sql != "" {
				updateApprovalFixture(t, f, db, tc.sql)
			}
			f.send(t, "next delivery")
			renewed := f.requireApprovalPost(t, second)
			result, err := f.e.query(f.ctx, func() core.Result {
				c := f.e.state.Contacts[renewed]
				prior := f.e.state.Contacts[initial]
				return core.Result{"step": c.Approval.Step, "prior_resolved": !prior.ResolvedAt.IsZero()}
			})
			if err != nil || renewed == initial || result["step"] != tc.step || result["prior_resolved"] != true {
				t.Fatalf("contact did not re-arm correctly: %v / %v", result, err)
			}
		})
	}
}

func TestAntigravityApprovalClearingRearmsAndPreservesOtherCauses(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	db := writeAntigravityApprovalConversation(t, "(747,132,9)", false)
	f := newBusyAntigravityFixture(t)
	first := f.send(t, "first blocked message")
	second := f.send(t, "independent unread message")
	approval := f.requireApprovalPost(t, first)
	updateApprovalFixture(t, f, db, "UPDATE steps SET status=3 WHERE idx=747")
	third := f.send(t, "next delivery after completion")
	f.recheck(t, f.requireContactDeferral(t, 0))
	other := f.requireApprovalPost(t, second)
	updateApprovalFixture(t, f, db, "UPDATE steps SET status=9 WHERE idx=747")
	f.send(t, "next delivery after approval returns")
	f.recheck(t, f.requireContactDeferral(t, other))
	rearmed := f.requireApprovalPost(t, third)
	result, err := f.e.query(f.ctx, func() core.Result {
		original := f.e.state.Contacts[approval]
		return core.Result{
			"cleared": !original.Approval.ClearedAt.IsZero(),
			"other":   f.e.state.Contacts[other].Reason,
			"rearmed": f.e.state.Contacts[rearmed].Approval.Step,
		}
	})
	if err != nil || result["cleared"] != true || result["other"] != core.ContactReason("") ||
		result["rearmed"] != uint64(747) || approval == other || approval == rearmed || other == rearmed {
		t.Fatalf("approval clearing did not preserve independent alerts: %v / %v", result, err)
	}
}

func TestAntigravityApprovalUncertainWALPreservesExistingContact(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	db := writeAntigravityApprovalConversation(t, "(747,132,9)", false)
	f := newBusyAntigravityFixture(t)
	first := f.send(t, "first blocked message")
	second := f.send(t, "message deferred during WAL activity")
	alert := f.requireApprovalPost(t, first)
	if err := os.WriteFile(db+"-wal", []byte("recent journal placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.send(t, "delivery while the journal is uncertain")
	diagnostic, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	if err != nil {
		t.Fatal(err)
	}
	deferred, ok := diagnostic["contact_deferred"].(core.Result)
	if !ok {
		t.Fatal("journal activity did not defer the contact")
	}
	if err := os.Remove(db + "-wal"); err != nil {
		t.Fatal(err)
	}
	f.recheck(t, deferred)
	result, err := f.e.query(f.ctx, func() core.Result {
		c := f.e.state.Contacts[alert]
		return core.Result{"count": c.Count, "serial": f.e.state.Messages[second].ContactEscalatedAt}
	})
	if err != nil || result["serial"] != alert || result["count"] != 3 {
		t.Fatalf("the confirmed same step did not retain its alert: %v / %v", result, err)
	}
}

func updateApprovalFixture(t *testing.T, f busyAntigravityFixture, db, sql string) {
	t.Helper()
	cmd := procexec.Command(f.ctx, "/usr/bin/sqlite3", "-init", os.DevNull, db, sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update approval fixture: %v %s", err, out)
	}
}

func (f busyAntigravityFixture) requireApprovalPost(t *testing.T, source uint64) uint64 {
	t.Helper()
	select {
	case m := <-f.posted:
		if m.Contact == nil || m.Contact.Message != source {
			t.Fatalf("expected a contact for message %d, got %+v", source, m.Contact)
		}
		return m.Serial
	case <-time.After(5 * time.Second):
		t.Fatalf("the contact for message %d did not post", source)
		return 0
	}
}

func (f busyAntigravityFixture) ageApprovalPost(t *testing.T, serial uint64, age time.Duration) {
	t.Helper()
	result, err := f.e.query(f.ctx, func() core.Result {
		contact := f.e.state.Contacts[serial]
		if contact == nil || contact.NotifiedAt.IsZero() || contact.Reason != core.ContactAntigravityApproval {
			return nil
		}
		then := time.Now().Add(-age)
		contact.WindowStart, contact.NotifiedAt = then, then
		return core.Result{"aged": true}
	})
	if err != nil || result["aged"] != true {
		t.Fatalf("fixture did not record the first approval post: %v / %v", result, err)
	}
}
