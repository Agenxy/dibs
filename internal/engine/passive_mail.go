// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func (e *Engine) outstandingUpdateCount(agent string) int {
	n := 0
	e.eachOutstandingUpdate(agent, nil, func(uint64) { n++ })
	return n
}

func (e *Engine) eachOutstandingUpdate(agent string, skip func(uint64) bool, visit func(uint64)) {
	for _, g := range e.outcomeGroups(agent) {
		for _, u := range g.units {
			if skip == nil || !skip(u.serial) {
				visit(u.serial)
			}
		}
	}
	groups := map[senderWakeTurnGroup]bool{}
	for _, notice := range e.takeNotices(agent) {
		if !e.pendingUpdate(agent, notice) || (skip != nil && skip(notice.Serial)) {
			continue
		}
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

func (e *Engine) pendingUpdate(agent string, n notice) bool {
	if routineSenderWakeReport(n) {
		return false
	}
	switch n.Kind {
	case senderWakeDelayed, senderWakeFailed:
		// A delivery warning is news once, even when the sender has yet to
		// pull or acknowledge the diagnostic record.
		return e.noticeDue(agent, n)
	default:
		return true
	}
}

// Natural hooks show only items that have not already been presented.
// Mail and update pointers remain separate from acknowledgements and reads.
func (e *Engine) passiveMailboxDigest(l *core.Agent, now time.Time) hookPresentation {
	return e.passiveMailboxExceptSocketPrompt(l, now, socketOffer{})
}

func (e *Engine) passiveMailboxExceptSocketPrompt(l *core.Agent, now time.Time, offered socketOffer) hookPresentation {
	mail := e.passiveMailSelection(l.ID, offered.mail)
	announcements, announceKeys := e.dueAnnouncements(l.ID)
	announcements, announceKeys = omitSocketPromptAnnouncements(announcements, announceKeys, offered.announcements)
	// The prompt hook provides references to the selected updates. It does
	// not quote outcome bodies or advance their explicit read watermark.
	var updates, noticeKeys []string
	for _, notice := range e.unseenNotices(l.ID) {
		key := noticeKey(l.ID, notice.Serial)
		if len(offered.promptNotices) > 0 && socketPromptNamesNotice(l.ID, notice, offered.promptNotices) {
			continue
		}
		line := notice.Text
		if notice.ReadParent && notice.Kind == "message.done" {
			if m := e.state.Messages[notice.Msg]; m != nil && m.Deliverable != "" {
				line += ": delivered at " + boundedDeliverable(m.Deliverable)
			}
		}
		updates = append(updates, line)
		noticeKeys = append(noticeKeys, key)
	}
	if len(mail)+len(announcements)+len(updates) == 0 {
		return hookPresentation{}
	}
	var b strings.Builder
	if len(announcements)+len(updates) > 0 {
		b.WriteString(hookDigestCounts(e.agentName(l.ID), nil, announcements, updates, len(updates)))
	} else {
		fmt.Fprintf(&b, "Dibs: %d new mail item(s).\n", len(mail))
	}
	shown := e.passiveMailLines(&b, mail, now)
	return hookPresentation{
		text: strings.TrimSpace(b.String()), mail: shown, notices: noticeKeys, announcements: announceKeys,
	}
}

func (e *Engine) passiveMailSelection(agent string, offered []string) []*core.Message {
	var mail []*core.Message
	for _, m := range e.wakeOrderedMail(agent) {
		if len(mail) == core.MaxMailboxPage {
			break
		}
		if m.Consumed || m.Terminal() || e.messagePresented(agent, m) ||
			slices.Contains(offered, noticeKey(agent, m.Serial)) {
			continue
		}
		mail = append(mail, m)
	}
	return mail
}

func socketPromptNamesNotice(agent string, n notice, shown []socketPromptNotice) bool {
	key := restartNoticeKey(agent, n)
	return slices.ContainsFunc(shown, func(item socketPromptNotice) bool { return item.key == key })
}

func omitSocketPromptAnnouncements(lines, keys, offered []string) (remaining, remainingKeys []string) {
	if len(offered) == 0 {
		return lines, keys
	}
	for i, key := range keys {
		if !slices.Contains(offered, key) {
			remaining = append(remaining, lines[i])
			remainingKeys = append(remainingKeys, key)
		}
	}
	return remaining, remainingKeys
}

func (e *Engine) passiveMailLines(b *strings.Builder, mail []*core.Message, now time.Time) []fyiPresentation {
	var shown []fyiPresentation
	for _, m := range mail {
		item := e.compactMail(m, now)
		written := e.socketWritten["mail:"+noticeKey(m.To, m.Serial)]
		full := m.Type == core.MsgNotify && !written && item["body_truncated"] != true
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
	now := time.Now()
	if err := e.presentHook(out, event, l, e.passiveMailboxDigest(l, now), now); err != nil {
		return core.Result{"error": err}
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
