// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package wakeexec

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// PendingStatus is safe on argv and across the joined-host wire. The receiver
// renders a fixed vocabulary and numbers, never text from a mailbox.
type PendingStatus struct {
	Unread, Questions, Approvals, Unacknowledged, Announcements, Updates PendingItems
}

// PendingItems counts the items in one category and samples three distinct serials.
type PendingItems struct {
	Count   int
	Serials [3]uint64
}

// Add counts an item and records its serial if it fits the sample.
func (g *PendingItems) Add(serial uint64) {
	g.Count++
	for i, shown := range g.Serials {
		if shown == serial {
			return
		}
		if shown == 0 {
			g.Serials[i] = serial
			return
		}
	}
}

type pendingLabel struct {
	singular, plural string
}

var pendingLabels = [...]pendingLabel{
	{"unread message", "unread messages"},
	{"unanswered question", "unanswered questions"},
	{"approval", "approvals"},
	{"unacknowledged message", "unacknowledged messages"},
	{"unacknowledged announcement", "unacknowledged announcements"},
	{"update", "updates"},
}

func (s *PendingStatus) groups() [len(pendingLabels)]PendingItems {
	return [...]PendingItems{s.Unread, s.Questions, s.Approvals, s.Unacknowledged, s.Announcements, s.Updates}
}

// Count returns the total across all pending categories.
func (s *PendingStatus) Count() int {
	count := 0
	for _, g := range s.groups() {
		count += g.Count
	}
	return count
}

// AppendTo adds one status line if any items are pending.
func (s *PendingStatus) AppendTo(text string) string {
	if s == nil {
		return text
	}
	var items []string
	for i, g := range s.groups() {
		if g.Count > 0 {
			items = append(items, g.render(pendingLabels[i]))
		}
	}
	if len(items) == 0 {
		return text
	}
	line := "Pending: " + strings.Join(items, ", ") + "."
	if text == "" {
		return line
	}
	return strings.TrimRight(text, "\n") + "\n" + line
}

func (g PendingItems) render(label pendingLabel) string {
	name := label.plural
	if g.Count == 1 {
		name = label.singular
	}
	text := fmt.Sprintf("%d %s", g.Count, name)
	var ids []string
	seen := make(map[uint64]bool, len(g.Serials))
	for _, serial := range g.Serials {
		if len(ids) == g.Count {
			break
		}
		if serial != 0 && !seen[serial] {
			ids = append(ids, "#"+strconv.FormatUint(serial, 10))
			seen[serial] = true
		}
	}
	if len(ids) == 0 {
		return text
	}
	detail := strings.Join(ids, ", ")
	if more := g.Count - len(ids); more > 0 {
		detail += fmt.Sprintf(" and %d more", more)
	}
	return text + " (" + detail + ")"
}

var pendingSuffix = func() *regexp.Regexp {
	var labels []string
	for _, label := range pendingLabels {
		labels = append(labels, label.singular, label.plural)
	}
	item := `[1-9][0-9]{0,18} (?:` + strings.Join(labels, "|") +
		`)(?: \(#[1-9][0-9]{0,19}(?:, #[1-9][0-9]{0,19}){0,2}(?: and [1-9][0-9]{0,18} more)?\))?`
	return regexp.MustCompile(`^Pending: ` + item + `(?:, ` + item + `){0,5}\.$`)
}()

// Preserve the historical wake identifiers for durable queue observation.
func splitPending(text string) (notice, suffix string) {
	head, tail, ok := strings.Cut(text, "\n")
	if ok && len(tail) <= 1024 && pendingSuffix.MatchString(tail) {
		return head, "\n" + tail
	}
	return text, ""
}
