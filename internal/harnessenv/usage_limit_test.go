// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"encoding/json"
	"testing"
	"time"
)

// The message is ChatGPT's own wording, measured on 2026-12-08 when every
// agent on one account failed four turns in 22 seconds. The reset time is
// the app's local time; a message without one yields no guessed time.
func TestUsageLimitFailureNamesTheAccountAndItsResetTime(t *testing.T) {
	loc := time.FixedZone("PST", -8*3600)
	got := parseUsageLimitRetry("You’ve hit your usage limit. Visit https://chatgpt.com/settings/usage to "+
		"purchase more credits or try again at Dec 9th, 2026 11:38 PM.", loc)
	if want := time.Date(2026, 12, 9, 23, 38, 0, 0, loc); !got.Equal(want) {
		t.Fatalf("reset time = %v, want %v", got, want)
	}
	for _, day := range []string{"1st", "2nd", "3rd", "21st"} {
		if parseUsageLimitRetry("try again at Jan "+day+", 2027 9:05 AM.", loc).IsZero() {
			t.Fatalf("ordinal %s was not parsed", day)
		}
	}
	if !parseUsageLimitRetry("You’ve hit your usage limit.", loc).IsZero() {
		t.Fatal("a message without a time must not produce one")
	}

	var row codexTurnRecord
	line := `{"timestamp":"2026-12-09T00:41:38Z","type":"event_msg","payload":{"type":"task_complete",` +
		`"turn_id":"t","last_agent_message":null,"error":{"message":"try again at Dec 9th, 2026 11:38 PM.",` +
		`"codex_error_info":"usage_limit_exceeded"}}}`
	if err := json.Unmarshal([]byte(line), &row); err != nil {
		t.Fatal(err)
	}
	completion := row.wakeCompletion(time.Date(2026, 12, 9, 0, 41, 0, 0, time.UTC))
	if !completion.Failed() || completion.Cause != CodexCauseUsageLimit || completion.RetryAt.IsZero() {
		t.Fatalf("usage-limit completion = %+v", completion)
	}
	row.Payload.Error.Code = json.RawMessage(`"other"`)
	if c := row.wakeCompletion(time.Time{}); c.Cause != "" || !c.RetryAt.IsZero() {
		t.Fatalf("an ordinary failure was given an account cause: %+v", c)
	}
}
