// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func (e *Engine) outstandingUpdateCount(agent string) int {
	n := 0
	e.eachOutstandingUpdate(agent, func(uint64) { n++ })
	return n
}

func (e *Engine) eachOutstandingUpdate(agent string, visit func(uint64)) {
	for _, g := range e.outcomeGroups(agent) {
		for _, u := range g.units {
			visit(u.serial)
		}
	}
	groups := map[senderWakeTurnGroup]bool{}
	for _, notice := range e.takeNotices(agent) {
		if group, grouped := notice.senderWakeTurnGroup(); grouped {
			if !groups[group] {
				visit(notice.Serial)
				groups[group] = true
			}
			continue
		}
		if !notice.ReadParent {
			visit(notice.Serial)
		}
	}
}

// Natural hooks show only items that have not already been presented.
// Mail and update pointers remain separate from acknowledgements and reads.
func (e *Engine) passiveMailboxDigest(l *core.Agent, now time.Time) string {
	var mail []*core.Message
	for _, m := range e.wakeOrderedMail(l.ID) {
		if len(mail) == core.MaxMailboxPage {
			break
		}
		if m.Consumed || m.Terminal() || e.messagePresented(l.ID, m) {
			continue
		}
		mail = append(mail, m)
	}
	announcements, announceKeys := e.dueAnnouncements(l.ID)
	// The prompt hook provides references to the selected updates. It does
	// not quote outcome bodies or advance their explicit read watermark.
	var updates, noticeKeys []string
	for _, notice := range e.unseenNotices(l.ID) {
		line := notice.Text
		if notice.ReadParent && notice.Kind == "message.done" {
			if m := e.state.Messages[notice.Msg]; m != nil && m.Deliverable != "" {
				line += ": delivered at " + boundedDeliverable(m.Deliverable)
			}
		}
		updates = append(updates, line)
		noticeKeys = append(noticeKeys, noticeKey(l.ID, notice.Serial))
	}
	if len(mail)+len(announcements)+len(updates) == 0 {
		return ""
	}
	var b strings.Builder
	if len(announcements)+len(updates) > 0 {
		b.WriteString(hookDigestCounts(e.agentName(l.ID), nil, announcements, updates, len(updates)))
	} else {
		fmt.Fprintf(&b, "Dibs: %d new mail item(s).\n", len(mail))
	}
	shown := e.passiveMailLines(&b, mail)
	digest := strings.TrimSpace(b.String())
	preview := core.Result{}
	addDelivery(preview, "Stop", digest)
	if resultFitsFYIPresentation(preview) {
		if err := e.recordFYIPresentation(l, shown, now); err != nil {
			panic(err)
		}
	}
	e.markNoticePresentation(l, noticeKeys)
	e.markPresentation(l, "mail:", presentedMailKeys(l.ID, shown))
	e.markPresentation(l, "announcement:", announceKeys)
	return digest
}

func (e *Engine) passiveMailLines(b *strings.Builder, mail []*core.Message) []fyiPresentation {
	var shown []fyiPresentation
	for _, m := range mail {
		item := e.compactMail(m, time.Now())
		full := m.Type == core.MsgNotify && item["body_truncated"] != true
		shown = append(shown, fyiPresentation{serial: m.Serial, full: full})
		if full {
			fmt.Fprintf(b, "  #%d notify from %q: %q.\n", m.Serial, e.agentName(m.From), item["body"])
			continue
		}
		fmt.Fprintf(b, "  #%d %s from %q, %s: read_mail(%d) has the full envelope.\n",
			m.Serial, m.Type, e.agentName(m.From), m.State, m.Serial)
	}
	return shown
}

func (e *Engine) passiveHookOutput(l *core.Agent, event string, strict bool) core.Result {
	out := core.Result{"agent": l.ID, "queued": "passive recovery at a natural activation; wake freshness is unchanged"}
	var digest string
	if event == "SessionStart" {
		status := e.mailboxPendingStatus(l.ID)
		digest = status.AppendTo(e.passiveMailboxDigest(l, time.Now()))
	} else {
		digest = e.passiveMailboxDigest(l, time.Now())
	}
	if digest != "" {
		addDelivery(out, event, digest)
	}
	return e.hookOutput(out, strict, event)
}

func (e *Engine) quietHookOutput(l *core.Agent, event string, strict bool) core.Result {
	if event == "SessionStart" {
		return e.passiveHookOutput(l, event, strict)
	}
	// The agent id is needed by PreToolUse to resolve a subagent's parent.
	// No mail digest is injected on this quiet path.
	return e.hookOutput(core.Result{"agent": l.ID}, strict, event)
}
