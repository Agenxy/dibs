// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"regexp"
	"time"
)

// CodexTurnCause names a reason a turn failed that no hook or wake can fix:
// the account's, or the content's. It is derived from the rollout on this
// machine and never ledgered.
type CodexTurnCause string

// CodexCauseUsageLimit is ChatGPT refusing every turn until the account's
// usage resets; no thread-level remedy applies.
const CodexCauseUsageLimit CodexTurnCause = "usage_limit"

// CodexCauseCyberPolicy is ChatGPT's cybersecurity classifier refusing the
// thread's content. The refusal follows the thread, not the wake, so every
// wake into it repeats it; the remedy is the person's, never Dibs'.
const CodexCauseCyberPolicy CodexTurnCause = "cyber_policy"

// CodexCauseMisalignmentPolicy is ChatGPT's safety system blocking the
// thread's turns as "potentially unintended activity"
// (misalignment_policy_violation). Like cyber_policy it follows the thread's
// content, so another wake repeats it and the remedy is the person's.
const CodexCauseMisalignmentPolicy CodexTurnCause = "misalignment_policy_violation"

// usageLimitRetry matches the reset time ChatGPT states, for example
// "try again at Dec 9th, 2026 11:38 PM." The time is the app's local time.
var usageLimitRetry = regexp.MustCompile(
	`try again at ([A-Z][a-z]{2}) (\d{1,2})(?:st|nd|rd|th), (\d{4}) (\d{1,2}:\d{2} [AP]M)`)

// usageLimit reports whether the turn failed because the account ran out of
// usage, and when the harness said to try again. A missing or unparseable
// time leaves RetryAt zero rather than guessing one.
func (row codexTurnRecord) usageLimit() (CodexTurnCause, time.Time) {
	failure := row.Payload.Error
	if failure == nil || string(failure.Code) != `"usage_limit_exceeded"` {
		return "", time.Time{}
	}
	return CodexCauseUsageLimit, parseUsageLimitRetry(failure.Message, time.Local)
}

func parseUsageLimitRetry(message string, loc *time.Location) time.Time {
	m := usageLimitRetry.FindStringSubmatch(message)
	if m == nil {
		return time.Time{}
	}
	at, err := time.ParseInLocation("Jan 2 2006 3:04 PM", m[1]+" "+m[2]+" "+m[3]+" "+m[4], loc)
	if err != nil {
		return time.Time{}
	}
	return at
}
