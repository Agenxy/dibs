// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// An approved request is work the agent said it would do.
//
// Until the agent reports it done (respond disposition "done"), it is an open
// obligation and counts exactly like a declaration that says the agent is
// working: a turn Dibs started that ends with one open is continued
// (continuation.go), and the row lists what it owes. Part E of the
// design agreed with k7-dev (Dibs #1129): a worker that approved #1123 and
// stopped looked exactly like one that had finished it.
//
// Bounded to core.ObligationWindow after approval. Approval has always existed and
// "done" has not, so every request approved before this shipped would
// otherwise read as owed forever, and an agent with a long history would be
// woken for work it finished weeks ago. A day covers a worker's real
// backlog; an older approval is history.

const maxObligationQuote = 200

// obligationsOf are the requests this agent approved and has not reported
// done, newest first. On the writer loop.
func (e *Engine) obligationsOf(agent string, now time.Time) []*core.Message {
	var owed []*core.Message
	for _, m := range e.state.MailTo(agent) {
		if m.To != agent || !m.Owed(now) {
			continue
		}
		owed = append(owed, m)
	}
	sort.Slice(owed, func(i, j int) bool { return owed[i].Serial > owed[j].Serial })
	return owed
}

// workSlotsOf is everything the agent is committed to: its declarations, and
// each open obligation as a declaration in its own words would read. The
// obligation's version advances when its recipient reports progress.
// Reporting one done removes it.
func (e *Engine) workSlotsOf(l *core.Agent, now time.Time) []core.Slot {
	return workSlots(l, e.obligationsOf(l.ID, now), true)
}

// workSlots is workSlotsOf, and with quote false the owed requests carry a
// fixed text instead of a quote of their body: for a caller that reads only
// which slots are open (open means not waiting and with text), which is what
// the board's `work` word needs for every row on every read.
func workSlots(l *core.Agent, obligations []*core.Message, quote bool) []core.Slot {
	slots := slotsOf(l)
	var parked map[uint64]core.Slot
	for _, m := range obligations {
		if m.State == core.MsgStateQueued {
			continue
		} // accepted for later, not working
		text := "approved request, not yet reported done"
		if quote {
			body := squashSpace(m.Body, maxObligationQuote)
			if len(body) > maxObligationQuote {
				body = body[:maxObligationQuote] + "..."
			}
			text = fmt.Sprintf("approved request from %s, not yet reported done: %s", m.From, body)
		}
		owed := core.Slot{
			ID:            fmt.Sprintf("request %d", m.Serial),
			Text:          text,
			UpdatedSerial: requestSlotActivity(m).serial,
		}
		if parked == nil {
			parked = parkedSerials(slots)
		}
		if park, ok := parked[m.Serial]; ok {
			owed.Waiting = park.Waiting
			owed.UpdatedSerial = max(owed.UpdatedSerial, park.UpdatedSerial)
		}
		slots = append(slots, owed)
	}
	return slots
}

// parkedSerials maps each owed request a waiting declaration names to that
// declaration.
//
// An owed request blocked on somebody else could not be parked: it was added
// as work in progress whatever the agent declared, so a worker whose published
// work was held by an owner decision was continued for it again and again,
// and its only way out was a "done" that would have been false. Reported by
// k7-dev for request #2540. A declaration with `waiting` set and
// `request:<serial>` (or `msg:<serial>`) in its refs now parks that request:
// it inherits the wait until an event arrives. Linked explicitly, by the
// agent, because a wait on one thing is not a
// wait on everything it owes.
//
// For every serial at once, built once per row: the first waiting slot, in
// slot order, naming each request. A ref names a serial only in its canonical
// spelling, as the formatted comparison this replaced required.
func parkedSerials(slots []core.Slot) map[uint64]core.Slot {
	out := map[uint64]core.Slot{}
	for _, s := range slots {
		if strings.TrimSpace(s.Waiting) == "" {
			continue
		}
		for _, r := range s.Refs {
			r = strings.ToLower(strings.TrimSpace(r))
			digits, ok := strings.CutPrefix(r, "request:")
			if !ok {
				digits, ok = strings.CutPrefix(r, "msg:")
			}
			if !ok {
				continue
			}
			n, err := strconv.ParseUint(digits, 10, 64)
			if err != nil || strconv.FormatUint(n, 10) != digits {
				continue
			}
			if _, seen := out[n]; !seen {
				out[n] = s
			}
		}
	}
	return out
}

// owedSerials is the row's `owes`.
func (e *Engine) owedSerials(agent string, now time.Time) []uint64 {
	var out []uint64
	for _, m := range e.obligationsOf(agent, now) {
		out = append(out, m.Serial)
	}
	return out
}

// UnansweredFrom is the note for a send that looks like an answer and is not
// one: the caller still owes `to` a response to a question or request `to`
// sent it, and a send does not give one.
//
// Measured 2026-10-01: a worker accepted request #2500 with a notify quoting
// "request2500", the request expired unanswered ten minutes later, and the
// task looked dropped although the worker had taken it. A notify is not a
// verdict, so nothing in the fold can treat it as one; what Dibs can do is
// say so at the moment it is sent.
func (e *Engine) UnansweredFrom(ctx context.Context, token, to string) string {
	res, err := e.query(ctx, func() core.Result {
		l, errRes := e.authRead(ctx, token, time.Now())
		if errRes != nil || l == nil {
			return core.Result{}
		}
		return core.Result{"note": unansweredNote(e.state, l.ID, to, time.Now())}
	})
	if err != nil {
		return ""
	}
	n, _ := res["note"].(string)
	return n
}

// unansweredNote is the decision, apart from the engine.
func unansweredNote(st *core.State, me, to string, now time.Time) string {
	var owed []*core.Message
	for _, m := range st.MailTo(me) {
		if m.To == me && m.From == to && m.Expecting() && !m.Terminal() {
			owed = append(owed, m)
		}
	}
	if len(owed) == 0 {
		return ""
	}
	sort.Slice(owed, func(i, j int) bool { return owed[i].Serial < owed[j].Serial })
	var parts []string
	for _, m := range owed {
		verbs := "answer|decline"
		if m.Type == core.MsgRequest {
			verbs = "approve|deny|decline"
		}
		left := ""
		if !m.Deadline.IsZero() {
			left = fmt.Sprintf(", %s left", m.Deadline.Sub(now).Round(time.Minute))
		}
		parts = append(parts, fmt.Sprintf("#%d (a %s%s): respond(%d, %s)", m.Serial, m.Type, left, m.Serial, verbs))
	}
	return "sent, but this does not answer what " + to + " is waiting on from you: " +
		strings.Join(parts, "; ") + ". A message is not a response, so the ask stays open and " +
		"expires unanswered at its deadline"
}
