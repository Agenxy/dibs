// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// Coordinator capabilities.
//
// The shape a fleet actually takes is one or a few trusted agents directing many
// workers. Before this, the human had to relay between them by hand, which is
// exactly the failure in REQUIREMENTS.md. A coordinator gets two powers, chosen
// because each removes a place a human was previously the transport:
//
//   - broadcast  : address the whole fleet at once (implemented in the engine
//     as N ordinary sends, so each message keeps its own serial and ledger
//     entry; a single op cannot own N message identities without breaking the
//     one-change-one-serial invariant).
//   - force_release: unstick a shared resource whose holder is gone, instead
//     of waiting out a lease or restarting the daemon.
//
// It gets no power to read a LIVE agent's mail. Breadth, not intrusion:
// `all_mail` is admin-only, and directing a fleet does not require reading its
// private correspondence.
//
// One exception, stated here because a flat "no power to read another agent's
// mail" was false and this is the file people quote. `adopt_agent` MOVES a
// dormant agent's mailbox onto a live one, and reading it afterwards is the
// entire point: it exists to rescue mail stranded in a row whose owner cannot
// come back, which is this product's most reported failure. A coordinator may
// perform it, so a coordinator can end up holding a dormant peer's messages.
//
// The limits that make that a rescue rather than a back door: the source must
// be non-active, the human's row is refused outright on both the direct call
// and the approve-a-request path, and every adoption is ledgered under the name
// of whoever did it. It is still a real power over private content, granted on
// STATUS rather than on any proof of continuity, and the honest description of
// the role includes it. A pre-release review flagged the older sentence as an
// authorisation contract that the implementation contradicted, and it was
// right; `internal/mcp/staff.md` had already documented the edge for the agents
// holding the role while this file went on denying it.

// IsCoordinator reports whether the agent may use coordinator powers. Admin
// implies coordinator: a role that could not do less than the tier below it
// would be a trap.
func (l *Agent) IsCoordinator() bool { return l.Role == RoleCoordinator || l.Role == RoleAdmin }

// IsAdmin reports whether the agent holds the full god view: including reading
// other agents' mail. Only a human grants this.
func (l *Agent) IsAdmin() bool { return l.Role == RoleAdmin }

// checkGrantRole rejects a role nobody has ever defined.
//
// Called from Admit, NOT from Apply, for the reason spelled out at
// checkGrantRequest: this is payload vocabulary, and Apply is the fold that
// replays a ledger written by older code. A vocabulary rule enforced there is
// retroactive, so the day the accepted set changes is the day the daemon
// refuses to boot on its own history. It sat in Apply here while the typed
// request path beside it did this correctly and carried the paragraph
// explaining why. Found by the pre-release review, which is now the fifth time
// this mistake has been caught in this repository.
func checkGrantRole(op *Op) error {
	if op.Kind != OpGrantRole {
		return nil
	}
	switch op.Mode {
	case RoleMember, RoleCoordinator, RoleAdmin:
		return nil
	}
	return errf("E_BAD_ROLE",
		"use member (default) | coordinator (broadcast + force_release) | admin (everything, including reading all mail)",
		"unknown role %q", op.Mode)
}

// applyGrantRole sets an agent's role. The engine admits this op only on the
// admin path (local secret + admin password), so an agent can never promote
// itself or another; the core just applies the recorded decision.
func (s *State) applyGrantRole(op *Op, now time.Time) (Result, []Event, error) {
	l, ok := s.Agents[op.To]
	if !ok {
		return nil, nil, errf("E_NO_AGENT", "check the board for live agents", "no agent %q", op.To)
	}
	// The vocabulary check is in Admit, not here. See checkGrantRole.
	role := op.Mode
	if l.Role == role || (l.Role == "" && role == RoleMember) {
		return Result{"ok": true, "agent": l.ID, "role": role, "changed": false}, nil, nil
	}
	l.Role = role
	evs := []Event{{Type: "agent.role_changed", Agent: l.ID, Data: map[string]any{"role": role}}}
	s.finish(&evs, now)
	return Result{"ok": true, "agent": l.ID, "role": role, "changed": true}, evs, nil
}

// applyForceRelease drops another agent's claim. Coordinator-only, ledgered, and
// reported to the holder: unsticking a shared resource is legitimate, doing it
// invisibly is not.
func (s *State) applyForceRelease(l *Agent, op *Op) (Result, []Event, error) {
	if !l.IsCoordinator() && !op.ProjectPower {
		return nil, nil, ErrNotCoordinator
	}
	path := CleanPath(op.Path)
	for i, c := range s.Claims {
		if c.Path != path {
			continue
		}
		// WHICH HOLDER, when the caller said. An absolute path names a
		// different file on each machine, so two agents holding
		// /workspace/repo/file.go on two computers is not a collision
		// and both claims are real; releasing the first match took the
		// protection off whichever happened to be earlier in the slice,
		// and left the one the coordinator meant in place. The ingress
		// refuses an ambiguous call rather than guessing (engine.Do), so
		// a request that arrives here without a holder is one that could
		// only mean this claim, or one from a board written before the
		// selector existed, which behaves exactly as it did. Round
		// forty-four of the pre-release review.
		if op.To != "" && c.Agent != op.To {
			continue
		}
		holder := c.Agent
		s.Claims = append(s.Claims[:i], s.Claims[i+1:]...)
		data := map[string]any{"path": path, "by": l.ID, "note": op.Note}
		if op.ProjectID != "" {
			data["project_id"] = op.ProjectID
		}
		return Result{"ok": true, "path": path, "was_held_by": holder},
			[]Event{{
				Type: "claim.force_released", Agent: l.ID, To: holder,
				Data: data,
			}}, nil
	}
	if op.To != "" {
		return nil, nil, errf("E_NO_CLAIM",
			"list claims via the board: that path may be held by a different agent, or by nobody",
			"agent %s holds no claim on %q", op.To, path)
	}
	return nil, nil, errf("E_NO_CLAIM", "list claims via the board", "no claim on %q", path)
}

// LiveAgentsExcept returns every live agent other than one, sorted: the engine
// uses it to fan a broadcast out deterministically.
func (s *State) LiveAgentsExcept(id string) []*Agent {
	out := make([]*Agent, 0, len(s.Agents))
	for _, l := range s.Agents {
		if l.ID == id || l.Status == StatusClosed || l.Status == StatusArchived {
			continue
		}
		out = append(out, l)
	}
	sortAgentsByID(out)
	return out
}

func sortAgentsByID(ls []*Agent) {
	for i := 1; i < len(ls); i++ {
		for j := i; j > 0 && ls[j-1].ID > ls[j].ID; j-- {
			ls[j-1], ls[j] = ls[j], ls[j-1]
		}
	}
}

// AgentBySession finds the agent bound to a harness session id. Used by lifecycle
// hooks, which know their session but hold no agent token.
func (s *State) AgentBySession(sid string) *Agent {
	return s.agentBySessionWhere(sid, func(*Agent) bool { return true })
}

// AgentBySessionOn is AgentBySession narrowed to the rows that may be on
// `host` (hookOnHost): the holder a claim from that machine can be taking
// the id from. `host-<ppid>` repeats across computers, and the global
// answer let a register on one machine take a dormant holder's binding on
// another. "" keeps the global answer, as before hosts existed.
func (s *State) AgentBySessionOn(sid, host string) *Agent {
	return s.agentBySessionWhere(sid, func(l *Agent) bool { return hookOnHost(l, host) })
}

// agentBySessionWhere is AgentBySession over the rows keep admits. The
// preferences below are the whole answer to "which of several holders", so
// a lookup that narrows the rows first (to one machine's, in AgentForHookOn)
// goes through here rather than picking among the narrowed rows its own
// way: the first version of the host-scoped lookup took whichever holder map
// iteration reached, and two siblings on one machine swapped per call.
func (s *State) agentBySessionWhere(sid string, keep func(*Agent) bool) *Agent {
	if sid == "" {
		return nil
	}
	// A STATED holder beats a GUESSED one, and beats map order.
	//
	// Two agents can hold one id: the daemon inferred it for one by directory,
	// and the session it actually belongs to later stated it. Returning
	// whichever Go's map iteration reached first made the answer random per
	// call, so the same hook could resolve to a different agent on consecutive
	// turns. Preferring the agent that STATED the id resolves that in favour of
	// the one that can prove it is the session, and it removes the
	// nondeterminism whether or not a reclaim ever happens.
	//
	// Done by preference rather than by deleting the loser's binding, because a
	// delete belongs in the fold and would be retroactive: replaying a ledger
	// written before this existed would start stripping bindings that were legal
	// when they were made.
	// AND AMONG STATED HOLDERS, the live one, then the lowest id. Two stated
	// holders is a state the takeover repair now prevents, but the lookup must
	// not be a coin flip while any ledger still holds one: the active row is
	// the one a hook is speaking for.
	var guessed, stated *Agent
	for _, l := range s.Agents {
		if l.Status == StatusArchived || l.Status == StatusClosed {
			continue
		}
		if !l.holdsSession(sid) || !keep(l) {
			continue
		}
		if !l.GuessedSession(sid) {
			// AND THE ONE THAT HELD IT FIRST. Every agent registering through
			// one bridge states the same `host-<ppid>`, on purpose, and "the
			// lowest id" let an agent registered later under a name that
			// sorted first take over the hooks of the one that had the
			// session first: it kept its binding and lost its routing. The
			// earliest row wins; the id decides only between rows created at
			// once. Found by the pre-release review, round fifty-three.
			if preferredHolder(l, stated) {
				stated = l
			}
			continue
		}
		// Sorted by id so two guessed holders do not swap between calls either.
		if guessed == nil || l.ID < guessed.ID {
			guessed = l
		}
	}
	// Only a guess holds it: still an answer, and a stable one.
	if stated != nil {
		return stated
	}
	return guessed
}

// preferredHolder reports whether a stated holder l displaces the current
// best: nothing yet, or active over not, or, both alike, the one that held
// the session first.
func preferredHolder(l, best *Agent) bool {
	if best == nil {
		return true
	}
	if (l.Status == StatusActive) != (best.Status == StatusActive) {
		return l.Status == StatusActive
	}
	return heldFirst(l, best)
}

// heldFirst reports whether a came before b: created earlier, or the lower
// id when they were created at once (or before creation serials existed).
func heldFirst(a, b *Agent) bool {
	if a.CreatedSerial != b.CreatedSerial {
		return a.CreatedSerial < b.CreatedSerial
	}
	return a.ID < b.ID
}

// SessionSpokenFor reports whether ANY agent row has ever answered to this
// session id, archived and closed rows included.
//
// A different question from AgentBySession, and the difference is the whole
// point. That one answers "who should this hook's mail go to", so it skips
// archived and closed rows: mail must not be delivered to an agent that is
// gone. Asked instead as "is this id free for somebody else to be given", that
// skip is a hole. An ephemeral row swept while its session kept running leaves
// a LIVE session's id looking unheld, and the directory inference then handed
// it to the next agent registering in that directory. Measured on this
// project's own board: one agent's unread list was rendered into another's
// context for hours.
//
// Archived is not free. The row is kept for ArchiveRetention, which is seven
// days against a one-hour join window, so an id whose agent was swept recently
// enough for the inference to consider it always still has a row here.
func (s *State) SessionSpokenFor(sid string) bool {
	if sid == "" {
		return false
	}
	for _, l := range s.Agents {
		if l.holdsSession(sid) {
			return true
		}
	}
	return false
}

// dropSession removes one session id from this agent, primary or alias, so
// exactly one row answers to a thread after it changes hands.
//
// Leaving it on both is worse than either outcome on its own: AgentBySession
// then has two stated holders to choose between and resolves by id order, so
// which agent a hook reaches stops depending on anything a reader can see.
func (a *Agent) dropSession(sid string) {
	if sid == "" {
		return
	}
	if a.SessionID == sid {
		a.SessionID = ""
	}
	if a.CurrentSession == sid {
		a.setCurrentSession("")
	}
	a.SessionAliases = withoutString(a.SessionAliases, sid)
	a.GuessedSessions = withoutString(a.GuessedSessions, sid)
}

// HoldsSession reports whether this agent answers to that session id, as
// its primary or as one of the OTHER names the same session goes by. See
// Agent.SessionAliases. Exported for the engine's ingress, which asks it
// of the caller's own row.
func (a *Agent) HoldsSession(sid string) bool { return a.holdsSession(sid) }

func (a *Agent) holdsSession(sid string) bool {
	if a.SessionID == sid {
		return true
	}
	for _, alias := range a.SessionAliases {
		if alias == sid {
			return true
		}
	}
	return false
}

// AgentForHookBySessionOn is the first half of AgentForHookOn: the session id
// alone, with no directory fallback.
//
// Separate because whether the fallback runs is the OPERATOR's decision now
// (`[identity] unidentified`), and a decision with side effects belongs in the
// engine. Core still owns both rules; it just stopped assuming which one the
// caller wants.
func (s *State) AgentForHookBySessionOn(sid, host string) *Agent {
	return s.agentBySessionWhere(sid, func(l *Agent) bool { return hookOnHost(l, host) })
}

// AgentForHookByDirectoryOn is the other half: the single live agent working
// in this directory on this machine, or nil when none or more than one does.
//
// AMBIGUITY IS REFUSED, not guessed at, and that has not changed. Two agents
// in one repository is the normal state of this product.
func (s *State) AgentForHookByDirectoryOn(cwd, host string) *Agent {
	if cwd == "" {
		return nil
	}
	want := CleanPath(cwd)
	var found *Agent
	for _, l := range s.Agents {
		if l.Status == StatusArchived || l.Status == StatusClosed {
			continue
		}
		if l.Agent == nil || CleanPath(l.Agent.CWD) != want || !hookOnHost(l, host) {
			continue
		}
		if found != nil {
			return nil // ambiguous: refuse to guess
		}
		found = l
	}
	return found
}

// AgentForHookOn is AgentForHook for a hook that arrived from a known
// machine: the session id a bridge derives (`host-<ppid>`) repeats across
// computers, so a match on an agent recorded on ANOTHER machine is not this
// caller. The daemon's own id for a local caller, the bridge's assertion
// for a remote one, "" when the transport established none, which keeps
// every earlier answer. An agent that recorded no host is matched as
// before. Round twelve of the pre-release review reproduced beta's guard
// resolving to alpha across two hosts and allowing a write alpha held
// exclusively.
//
// Both halves, in order. The engine picks between them when the operator's
// [identity] policy says the directory guess is not always wanted; this
// remains the answer for a caller that wants the whole rule.
func (s *State) AgentForHookOn(sid, cwd, host string) *Agent {
	// One lookup, narrowed to the caller's machine, so the holder it picks
	// is the one AgentBySession would pick if the other machines' rows did
	// not exist: stated over guessed, active, held first.
	if l := s.agentBySessionWhere(sid, func(l *Agent) bool { return hookOnHost(l, host) }); l != nil {
		return l
	}
	// A session id that was SUPPLIED and matched nothing is positive evidence
	// this is a different session, not a hint to go looking for a neighbour.
	//
	// Without this, the directory fallback below attributed any unregistered
	// session to whichever single registered agent shared its working
	// directory, which is the normal state of two agents in one repository.
	// Verified against a running daemon: a session id that matched no agent was
	// handed the other agent's private mail INCLUDING the body ("SECRET: the
	// staging password is hunter2"), and guard_path returned
	// decision=allow basis=no-claim for a path that agent held EXCLUSIVELY,
	// the guard resolving the stranger to the claim holder and then reporting
	// that nothing claimed it.
	//
	// The fallback still serves what it was for: a harness whose hook genuinely
	// does not know its session id sends none, and is matched by directory. A
	// harness that sends one is taken at its word.
	if sid != "" {
		return nil
	}
	return s.AgentForHookByDirectoryOn(cwd, host)
}

// hookOnHost reports whether an agent may be the caller from host: yes when
// either side has no host to compare, and otherwise only when they match.
func hookOnHost(l *Agent, host string) bool {
	if host == "" || l == nil || l.Agent == nil || l.Agent.HostID == "" {
		return true
	}
	return l.Agent.HostID == host
}

// applyVouchChild issues a one-time secret the caller's subagent can present as
// proof of lineage.
//
// Parent arrives on the wire as a bare string, and the powers keyed off it are
// not cosmetic: a subagent speaks under its parent's membership, skips an
// exclusive space's queue, and is exempt from its parent's exclusive claims in
// the guard. Verified against a running daemon before this existed: an agent
// registering with parent:"victim" posted into the victim's exclusive space,
// joined instead of queueing, and got allow/no-claim for a path the victim held
// exclusively.
//
// Only the parent can issue this, because only the parent holds the token this
// op requires. A genuine subagent is spawned BY its parent, so handing it a
// secret costs nothing; an impostor has no way to obtain one.
func (s *State) applyVouchChild(l *Agent, op *Op) (Result, []Event, error) {
	if op.Nonce == "" {
		return nil, nil, errf("E_BAD_NONCE",
			"generate a random id (>=128-bit) and give it to the subagent you are spawning; "+
				"it registers with parent_nonce set to that value",
			"nonce required")
	}
	if len(op.Nonce) > s.Limits.MaxIDBytes {
		return nil, nil, errTooLarge("nonce", s.Limits.MaxIDBytes)
	}
	if l.ChildNonces == nil {
		l.ChildNonces = map[string]bool{}
	}
	if len(l.ChildNonces) >= maxChildNonces && !l.ChildNonces[op.Nonce] {
		return nil, nil, errf("E_LIMIT",
			"each voucher is consumed by the subagent that uses it; you have issued "+
				"many that were never used",
			"%d outstanding child vouchers (max)", len(l.ChildNonces))
	}
	l.ChildNonces[op.Nonce] = true
	return Result{
		"ok": true, "parent": l.ID, "outstanding": len(l.ChildNonces),
		"detail": "give this nonce to the subagent; it registers with parent=" + l.ID +
			" and parent_nonce=<nonce>. It is consumed on first use.",
	}, []Event{{Type: "agent.vouched_child", Agent: l.ID}}, nil
}

// CoordinatorID names the agent an addressed role resolves to, preferring a
// LIVE one.
//
// Map iteration is random, so "the first coordinator found" would be a different
// agent on each call and mail addressed to the role would scatter across
// however many hold it. Sorted by id after the liveness preference, so the
// answer is stable: the same board answers the same way twice, which is what
// makes it safe to record the resolution in the ledger.
//
// Preferring a live holder matters on a board like the one this was written
// against, where the standing coordinator was an agent nobody could log back
// into. Addressing the role has to reach somebody who can answer.
func (s *State) CoordinatorID() string {
	return s.coordinatorID(nil)
}

// RecoveryCoordinatorID selects an independent coordinator using the same
// ordering as the coordinator address.
func (s *State) RecoveryCoordinatorID(survivor *Agent) string {
	return s.coordinatorID(survivor)
}

func (s *State) coordinatorID(survivor *Agent) string {
	best, bestLive := "", false
	for _, l := range s.Agents {
		if l.Status == StatusClosed || l.Status == StatusArchived || !l.IsCoordinator() {
			continue
		}
		if survivor != nil && (l.ID == survivor.ID || !l.OtherHands(survivor)) {
			continue
		}
		live := l.Status == StatusActive
		switch {
		case best == "":
		case live && !bestLive:
		case live == bestLive && l.ID < best:
		default:
			continue
		}
		best, bestLive = l.ID, live
	}
	return best
}

// HasCoordinator reports whether any live agent already holds the role.
//
// Asked once at startup, to decide whether a launch claim is worth minting: a
// board that has settled the question must not offer to settle it again.
// Defined as CoordinatorID, not as its own scan of the roster.
//
// This spelled out "not closed and is coordinator" and so counted an ARCHIVED
// holder, while CoordinatorID twenty lines above correctly ignores archived
// agents. Startup asks this before installing the bootstrap claim, so a board
// whose only coordinator had been swept deleted its stale claim, minted no
// replacement on the strength of a coordinator that does not exist, and came up
// with no coordinator and no way to get one: the archived identity has no
// recoverable token or nonce. Round six fixed the ingress predicate and left
// this one, which is the copy the production startup path actually consults.
// Found by the pre-release review, twice, in two different functions.
func (s *State) HasCoordinator() bool {
	return s.CoordinatorID() != ""
}

// maxSessionAliases bounds what one agent accumulates. A session has two names
// in the worst case seen (bridge and hook); the spare room is for a harness
// that restarts its hooks under a new id without the agent re-registering.
const maxSessionAliases = 8

// bindHarnessSession records another name for this agent's harness session,
// returning the id it stored or "" when nothing changed.
//
// Never an id a caller sent: no tool takes this parameter, so it arrives empty
// from every caller and is filled only by the daemon's announced-session join
// (see engine.announcedSession, which is also where the length bound lives). A
// rule here would be retroactive, because this runs in the fold that replays
// the ledger.
//
// Reachable from check_in and update as well as register because the agents it
// fixes are already registered. An agent registered before the join existed has
// no reason to ever register again; without this it stays unreachable by its
// own harness's hooks forever, while every call it makes reports success.
// bindHarnessSessionAs is bindHarnessSession plus whether the id was a GUESS.
//
// Recorded on the agent so a later first-hand claim can take an inferred
// binding back without being able to take a stated one. See Op.SessionGuessed.
// currentFrom records which of the ids an op carries is the activation the
// caller is on. The alias the daemon joins at ingress wins when there is one,
// because bindHarnessSessionAs made it current; otherwise the session id the
// caller stated is the one it is speaking from. Session-based recovery used
// to leave the current session where it was: an agent holding threads B and
// C with C current, recovered by session_id B with no alias, was still woken
// on C. Found by the pre-release review, round eleven.
//
// held says whether the op's session id was this row's BEFORE the path that
// calls this moved anything: the recovery paths install the stated id as the
// primary first, so by the time this looks it is always held, and the one
// question that matters, same activation or a new one, has to be asked
// earlier and carried in.
func (a *Agent) currentFrom(op *Op, held bool) {
	if op.SessionID != "" && a.holdsSession(op.SessionID) {
		// STATED, so no longer a guess. Nonce recovery restored a row whose
		// session had been inferred, kept the guess, and a stranger's
		// metadata could take the session through ordinary ingress. Found by
		// the pre-release review, round sixteen.
		a.GuessedSessions = withoutString(a.GuessedSessions, op.SessionID)
	}
	if op.SessionID == "" || !a.holdsSession(op.SessionID) {
		return
	}
	a.setCurrentSession(a.currentAfter(op, held))
}

// currentAfter is the session that applying op would leave current, without
// applying it: the rules of bindHarnessSession and currentFrom, asked
// together, so a path that must decide whether an op CHANGES anything asks
// the same question the fold will answer. Comparing fields one at a time
// read an identical retry that stated a synthetic primary beside a thread
// alias as a change on every call, and ledgered it every time. Found by the
// pre-release review, round fifty-seven.
//
// held says whether the stated session id was this row's before the path
// that calls this moved anything (see currentFrom).
func (a *Agent) currentAfter(op *Op, held bool) string {
	cur := a.CurrentSession
	if alias := op.SessionAlias; alias != "" {
		// bindHarnessSession: the alias becomes current, unless it is a
		// synthetic id already held re-asserted over a thread.
		keep := a.holdsSession(alias) && !LooksLikeThreadID(alias) && LooksLikeThreadID(cur)
		if !keep {
			cur = alias
		}
	}
	if op.SessionID == "" {
		return cur
	}
	// THE SAME ACTIVATION NAMING ITSELF AGAIN. An op whose session id and
	// alias are both the bridge's own id is a new activation when the bridge
	// restarted and the same one when it registered again inside its TTL:
	// an id this row already held is the activation it is in, and a
	// synthetic one does not displace its thread. Found by the pre-release
	// review, round forty-four.
	if held && !LooksLikeThreadID(op.SessionID) && LooksLikeThreadID(cur) {
		return cur
	}
	// A THREAD BEATS A SYNTHETIC ID. The alias, when there is one, is what
	// the harness reported and was the current session over anything stated,
	// which is right when it is the thread and wrong when it is the bridge's
	// own `host-<ppid>` (round thirty-seven). And the bridge naming its own
	// NEW activation, as session and alias both, is a new activation: the op
	// says it twice; that is the signal.
	statedThread := LooksLikeThreadID(op.SessionID) && !LooksLikeThreadID(op.SessionAlias)
	if op.SessionAlias != "" && !statedThread && op.SessionAlias != op.SessionID {
		return cur
	}
	return op.SessionID
}

// yieldSessionsHeldElsewhere drops from a revived row every session id that
// another live row holds. A retired holder keeps its bindings on its row,
// the ingress counts a retired row as no holder, so another agent takes the
// id while it is gone; nonce recovery then revived the old row with its
// bindings intact: two active holders, and hooks resolving to the old one.
// The id was taken while this row was away, so the live holder keeps it.
// Every other row is consulted, not a lookup that picks one of two holders
// by map order. Found by the pre-release review, round seventeen.
func (s *State) yieldSessionsHeldElsewhere(l *Agent) {
	ids := append([]string{l.SessionID}, l.SessionAliases...)
	ids = append(ids, l.GuessedSessions...)
	for _, sid := range ids {
		if sid == "" {
			continue
		}
		for _, o := range s.Agents {
			if o.ID != l.ID && !o.Gone() && o.holdsSession(sid) {
				l.dropSession(sid)
				break
			}
		}
	}
}

func (a *Agent) bindHarnessSessionAs(sid string, guessed, v7 bool) string {
	bound := a.bindHarnessSession(sid, v7)
	// AN ALREADY-HELD ID STILL CARRIES PROVENANCE, and this returned early on
	// one.
	//
	// bindHarnessSession reports "" when there is nothing NEW to bind, which is
	// the case when the caller names an id this agent already holds. That is
	// precisely the moment a session confirms an id first-hand, so returning
	// here left it marked as a guess: an agent that explicitly stated its own
	// session went on being reclaimable by anyone. The binding is unchanged; the
	// claim about where it came from is not. Found by the pre-release review.
	if bound == "" && sid != "" && a.holdsSession(sid) {
		bound = sid
	}
	if bound == "" {
		return ""
	}
	// Against THIS id, not against the agent. A stated re-assert of an id that
	// was previously a guess upgrades it, which is what makes an agent that
	// later names its own session stop being reclaimable.
	a.GuessedSessions = withoutString(a.GuessedSessions, bound)
	if guessed {
		a.GuessedSessions = append(a.GuessedSessions, bound)
	}
	return bound
}

// SameHands reports whether `other` is, as far as the board can tell, this
// agent under another name: a row minted from a session this agent holds or
// was itself minted from, the reverse, or a child this agent vouched for.
//
// Exported for the adoption rules in the engine: a coordinator may move a
// mailbox onto a third party and not onto itself, and a "third party" it
// registered from its own session holds no token the coordinator lacks.
func (a *Agent) SameHands(other *Agent) bool {
	if a == nil || other == nil || a.ID == other.ID {
		return a != nil && other != nil
	}
	if other.provenChildOf(a) || a.provenChildOf(other) {
		return true
	}
	// Session evidence speaks for ONE MACHINE. `host-<ppid>` and the
	// provenance copied from it repeat across computers, so two independent
	// bridges on two machines that shared a pid read as one agent, and a
	// stranded mailbox could not be adopted onto the genuinely separate one.
	// Lineage above is proven by a vouched secret and crosses machines; a
	// row with no recorded machine keeps the old answer. Round twenty-one of
	// the pre-release review.
	if !hookOnHost(a, hostOf(other)) {
		return false
	}
	return registeredFromOneAnother(a, other) || a.sharesASessionWith(other)
}

// registeredFromOneAnother reports whether either row was minted from a
// session the other holds or was itself minted from.
func registeredFromOneAnother(a, b *Agent) bool {
	from := func(x, y *Agent) bool {
		if x.RegisteredFrom == "" {
			return false
		}
		return x.RegisteredFrom == y.RegisteredFrom || x.RegisteredFrom == y.CurrentSession ||
			y.holdsSession(x.RegisteredFrom)
	}
	return from(b, a) || from(a, b)
}

// sharesASessionWith reports a session both rows answer to, whichever way
// it was bound: two rows registered through one bridge state the same
// `host-<ppid>`.
func (a *Agent) sharesASessionWith(other *Agent) bool {
	for _, sid := range other.sessions() {
		if sid != "" && (a.holdsSession(sid) || a.CurrentSession == sid) {
			return true
		}
	}
	return false
}

// sessions lists every id this agent answers to.
func (a *Agent) sessions() []string {
	out := make([]string, 0, 2+len(a.SessionAliases))
	if a.SessionID != "" {
		out = append(out, a.SessionID)
	}
	if a.CurrentSession != "" {
		out = append(out, a.CurrentSession)
	}
	return append(out, a.SessionAliases...)
}

// OtherHands reports whether `other` is, on the evidence the transport
// stamped, somebody else: not the same hands, and with a session or a
// registration provenance of its own to show for it. An agent registered
// with no session information at all (a stateless caller that sent none)
// cannot be told from one the coordinator minted for itself, so it is not
// other hands either way. Round seven of the pre-release review found the
// stateless route around SameHands.
//
// EVIDENCE, NOT PROOF, and SECURITY.md says so where the coordinator role is
// described. Nothing about a session is proven to the daemon: a caller on
// the raw API can register a puppet with an invented session id and this
// reads it as other hands, and no rule applied here can tell that puppet
// from a stranger. What this closes is every route an agent's own tooling
// takes, where the bridge stamps the truth; what remains is a coordinator
// speaking the raw API with the local secret, and that is bounded by the
// ledger, which records every adoption under the coordinator's name with
// the target's provenance. Round eight of the pre-release review.
func (a *Agent) OtherHands(other *Agent) bool {
	if a == nil || other == nil || a.SameHands(other) {
		return false
	}
	return other.RegisteredFrom != "" || len(other.sessions()) > 0
}

// GuessedSession reports whether THIS id was inferred for this agent rather
// than stated by it.
//
// Exported because the authorisation decision lives in the engine, at ingress,
// where a rejecting rule belongs: putting it in the fold would make replay
// depend on today's answer. See mayClaimSession.
func (a *Agent) GuessedSession(sid string) bool {
	for _, g := range a.GuessedSessions {
		if g == sid {
			return true
		}
	}
	return false
}

func withoutString(xs []string, drop string) []string {
	out := xs[:0]
	for _, x := range xs {
		if x != drop {
			out = append(out, x)
		}
	}
	return out
}

func (a *Agent) bindHarnessSession(sid string, v7 bool) string {
	if sid == "" {
		return ""
	}
	// Every path below leaves the id bound, so it is the current one whether
	// or not the binding itself is new: a return to a thread bound earlier
	// changes nothing in the sets and everything about which one to wake.
	//
	// EXCEPT A SYNTHETIC ID RE-ASSERTED OVER A THREAD. The bridge sends its
	// own `host-<ppid>` on every call, and each check_in bound it and made it
	// current over the thread this activation had stated or its hooks had
	// bound, so the configured wake lost its thread one call after gaining
	// it. An id already held is the same activation saying the same thing;
	// when it is not a thread and the current session is, the thread stays
	// current. A NEW non-thread id is a new activation and still takes over.
	// Found by the pre-release review, round thirty-seven.
	keepThread := a.holdsSession(sid) && !LooksLikeThreadID(sid) && LooksLikeThreadID(a.CurrentSession)
	if !keepThread {
		a.setCurrentSession(sid)
	}
	if sid == a.SessionID {
		return ""
	}
	if a.SessionID == "" {
		a.SessionID = sid
		return sid
	}
	for _, x := range a.SessionAliases {
		if x == sid {
			return ""
		}
	}
	a.SessionAliases = append(a.SessionAliases, sid)
	if n := len(a.SessionAliases); n > maxSessionAliases {
		// THE PROVENANCE GOES WITH THE ALIAS. Eviction dropped the id and kept
		// its entry in GuessedSessions, so that list grew without any bound at
		// all while the aliases stayed at eight: a hundred guessed bindings
		// left eight aliases and a hundred provenances, most of them naming ids
		// the agent no longer holds. It is replayable state, so it grows in the
		// ledger and in every replay of it, which is the shape of leak this
		// product can least afford.
		//
		// GATED, because it is a fold change like the rest of this cycle's.
		// GuessedSession() is read when deciding whether a resume CHANGED
		// anything, so dropping these on replay of a v0.0.6 ledger could stop
		// an op advancing the serial where the original fold advanced it, and
		// every serial after would disagree. Found by the pre-release review,
		// round seventy-two.
		if v7 {
			for _, gone := range a.SessionAliases[:n-maxSessionAliases] {
				a.GuessedSessions = withoutString(a.GuessedSessions, gone)
			}
		}
		a.SessionAliases = a.SessionAliases[n-maxSessionAliases:]
	}
	return sid
}

// LooksLikeThreadID reports whether s has the shape of a UUID: 8-4-4-4-12
// hex with hyphens. A harness thread id is one; the bridge's synthetic
// `host-<ppid>` is not, and neither is a name a person typed. Shape is a weak
// discriminator in general and an exact one here, which is why the fold and
// the waker both use it rather than a recorded provenance: the alternative
// was a new replayable field, and a json tag added to core is a thing this
// repository has already lost data to.
func LooksLikeThreadID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			isHex := (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}
