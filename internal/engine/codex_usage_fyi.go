// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import "github.com/agenxy/dibs/internal/core"

// An announcement remains readable, but its one wake has already been spent.
// Recovery never erases this replayable fact or claims it will retry that FYI.
func awaitingUsageFYI(m *core.Message) bool {
	return m != nil && m.Type == core.MsgNotify && m.State == core.MsgStatePending && !m.Consumed && m.FYIPresented()
}

func (e *Engine) awaitingUsageFYIFor(l *core.Agent, m *core.Message) bool {
	return awaitingUsageFYI(m) &&
		(e.currentUsageWake(l) != nil || e.currentUsageCause(l, e.codexTurnCauses[l.ID]))
}

func (e *Engine) usageFYIWaiting(l *core.Agent) core.Result {
	v := core.Result{"scope": "message"}
	if e.currentUsageCause(l, e.codexTurnCauses[l.ID]) {
		v = e.usageCheckPending(l)
	}
	v["usage_wake"], v["wake_check"] = "waiting_activation", "settled"
	v["outcome"] = "FYI already announced; waiting for the recipient's next activation"
	return v
}

func (e *Engine) usageAgentView(l *core.Agent) core.Result {
	u := e.currentUsageWake(l)
	if u == nil && !e.currentUsageCause(l, e.codexTurnCauses[l.ID]) {
		return nil
	}
	mail := e.state.Inbox(l.ID)
	for _, m := range mail {
		if e.state.UnreadMailboxMail(m, l.ID) {
			if u != nil && u.view != nil {
				return copyUsageView(u.view)
			}
			return nil
		}
	}
	for _, m := range mail {
		if awaitingUsageFYI(m) {
			return e.usageFYIWaiting(l)
		}
	}
	if u != nil && u.view != nil {
		return copyUsageView(u.view)
	}
	return nil
}
