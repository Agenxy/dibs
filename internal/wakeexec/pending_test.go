// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package wakeexec

import (
	"strings"
	"testing"
	"time"
)

func TestPendingStatusIsBoundedAndQueueRecognizesTheWake(t *testing.T) {
	var status PendingStatus
	if got := status.AppendTo(""); got != "" {
		t.Fatalf("empty mailbox generated text: %q", got)
	}
	for _, serial := range []uint64{7, 9, 11, 12, 13} {
		status.Questions.Add(serial)
	}
	want := "Pending: 5 unanswered questions (#7, #9, #11 and 2 more)."
	if got := status.AppendTo(""); got != want {
		t.Fatalf("rendered %q, want %q", got, want)
	}
	notice := status.AppendTo(Compose("request"))
	argv := []string{"codex", "queue", "--thread", "thread", "--message", notice}
	at := time.Date(2026, 12, 29, 15, 30, 0, 0, time.UTC)
	got := queueNoticeAt(argv, at)[5]
	if seen, ok := noticeIssuedAt(got); !ok || !seen.Equal(at) || !strings.HasSuffix(got, "\n"+want) {
		t.Fatalf("queue wake lost the status or issuance: %q (%v, %v)", got, seen, ok)
	}
	if _, ok := legacyWakeKind(notice + "\ntext from elsewhere"); ok {
		t.Fatal("a message with arbitrary appended text matched our wake format")
	}
}
