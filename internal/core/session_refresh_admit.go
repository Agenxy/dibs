// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

// An observed replacement has no agent token. It must name the existing row
// and carry the checked process stamp. Replay uses the recorded operation.
func (s *State) admitObservedSessionRefresh(op *Op) error {
	l := s.Agents[op.AgentID]
	if l.Retired() || !LooksLikeThreadID(op.SessionID) ||
		(l.HoldsSession(op.SessionID) && l.SessionIsCurrent(op.SessionID)) ||
		op.PID <= 1 || op.ProcStart <= 0 || op.ProcStart < l.ProcStart {
		return errf("E_BAD_SESSION_REFRESH", "observe the current process for the existing local session again",
			"session refresh has stale or incomplete evidence")
	}
	return nil
}
