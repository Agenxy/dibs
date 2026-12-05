// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procexec"
)

const approvalTestConversation = "01a10520-0000-7000-8000-000000000097"

func TestAntigravityContactReportsCommandApproval(t *testing.T) {
	if _, err := os.Stat("/usr/bin/sqlite3"); os.IsNotExist(err) {
		t.Skip("system sqlite3 is unavailable")
	}
	for _, tc := range []struct {
		name, steps, reason string
		hotJournal, unknown bool
	}{
		{"waiting-with-pending-tail", "(1,132,9),(2,132,1)", "antigravity_command_approval", false, false},
		{"command-completed", "(1,132,9),(2,132,3)", "", false, false},
		{"non-command-waiting", "(1,132,9),(2,15,9)", "", false, true},
		{"ambiguous-journal", "(1,132,9)", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeAntigravityApprovalConversation(t, tc.steps, tc.hotJournal)
			testAntigravityApprovalContact(t, tc.reason, tc.unknown)
		})
	}
}

func writeAntigravityApprovalConversation(t *testing.T, steps string, hotJournal bool) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dbDir := filepath.Join(home, ".gemini", "antigravity", "conversations")
	if err := os.MkdirAll(dbDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sql := "CREATE TABLE steps(idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, step_payload BLOB); " +
		"INSERT INTO steps(idx, step_type, status) VALUES " + steps
	db := filepath.Join(dbDir, approvalTestConversation+".db")
	cmd := procexec.Command(t.Context(), "/usr/bin/sqlite3", "-init", os.DevNull, db, sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup conversation database: %v %s", err, out)
	}
	if hotJournal {
		if err := os.WriteFile(db+"-wal", []byte("active journal placeholder"), 0o600); err != nil {
			t.Fatal(err)
		}
		// A stale journal still disqualifies the immutable snapshot, but does
		// not establish a current turn.
		past := time.Now().Add(-time.Hour)
		if err := os.Chtimes(db+"-wal", past, past); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func testAntigravityApprovalContact(t *testing.T, reason string, unknown bool) {
	t.Helper()
	f := newBusyAntigravityFixture(t)
	first := f.send(t, "private first request")
	f.send(t, "private second request")
	if reason == "" {
		f.recheck(t, f.requireContactDeferral(t, 0))
		if unknown {
			f.requireContactDeferral(t, 0)
			return
		}
	}
	select {
	case m := <-f.posted:
		if m.Contact == nil || m.Contact.Message != first || m.Body != "" ||
			!strings.Contains(m.Contact.OpenHint, approvalTestConversation) {
			t.Fatal("posted contact did not identify the original unread request")
		}
		got := strings.Contains(m.Contact.OpenHint, "waiting for your approval of a command in Antigravity")
		if got != (reason != "") {
			t.Errorf("approval hint=%v, want %v: %s", got, reason != "", m.Contact.OpenHint)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("contact notice was not posted")
	}
	diagnostic, err := f.e.DiagnoseWake(f.ctx, f.sender, "worker")
	escalation, _ := diagnostic["contact_escalation"].(core.Result)
	if err != nil || escalation["msg_serial"] != first || escalation["reason"] != core.ContactReason(reason) {
		t.Errorf("diagnose_wake did not record the observed cause %q: %v / %v", reason, diagnostic, err)
	}
}
