// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// stopReminderLead opens a Stop digest that only repeats open mail.
const stopReminderLead = "Not an error, still open in Dibs: "

// stopReminderAfter is how long an unanswered question waits before it may
// extend another turn, given how many Stop digests already showed it.
//
// Every one of those buys a model turn. A fixed two minutes meant that an
// agent ending turns all day was handed the same open questions each time,
// long after it had decided about them. The sender is still waiting, so the
// reminder never stops; it only gets rarer.
//
// Only shown digests count. A socket write proves nothing about the reader,
// so mail that may never have been seen keeps the short retry.
func stopReminderAfter(shown int) time.Duration {
	switch {
	case shown <= 1:
		return AnnounceRetry
	case shown == 2:
		return time.Hour
	case shown == 3:
		return 6 * time.Hour
	}
	return 24 * time.Hour
}

func (e *Engine) markShownAtStop(event string, keys []string) {
	if !isStopEvent(event) {
		return
	}
	for _, key := range keys {
		e.stopShown[key]++
	}
}

func (e *Engine) allShownAtStop(keys []string) bool {
	for _, key := range keys {
		if e.stopShown[key] == 0 {
			return false
		}
	}
	return len(keys) != 0
}

// markStopReminder keeps a repeat from being announced as new mail.
func markStopReminder(out core.Result) {
	if reason, ok := out["reason"].(string); ok {
		if digest, found := strings.CutPrefix(reason, stopReasonLead); found {
			out["reason"] = stopReminderLead + digest
		}
	}
}
