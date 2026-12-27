// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"sort"
	"time"
)

// reattachBySessionID recovers an agent that presented the same name and a
// harness session id it answers to, rotating its token.
//
// Lives beside resumeLiveAgent because the two are the same family: every way a
// returning agent gets back to its own mailbox instead of forking a sibling.
// Moved out of applyRegister when that file hit its length limit.
//
// TRUST BOUNDARY, stated precisely because it was once overstated. A session id
// is not a secret: the bridge derives one from the host's process id, which any
// same-user process can enumerate, and the agent's name is on the board. So
// presenting both rotates the token, which takes the mailbox, the actor identity
// and any role. An agent that CHOSE a nonce has a real secret and is deliberately
// not reachable this way; one that never chose is, because the alternative is
// that it can never recover at all.
//
// Returns nil when this is not that case, so the caller falls through to
// creating a new agent.
func (s *State) reattachBySessionID(op *Op, now time.Time) (Result, []Event) {
	if op.SessionID == "" || op.Nonce != "" {
		return nil, nil
	}
	l := s.pickReattachTarget(op)
	if l == nil {
		return nil, nil
	}
	s.applyReattachVouch(l, op)
	held := l.holdsSession(op.SessionID) // the target was picked by this id
	l.Token = op.NewToken
	l.LastCoordination = now
	l.Status, l.StaleReason = StatusActive, ""
	l.AckedSerial = 0 // re-arm the awareness gate: this is a new activation
	if op.Agent != nil {
		// MERGED, NEVER REPLACED, and this was a real drift.
		//
		// A returning session states what it knows, and what it knows is
		// whatever its harness filled in this time. Assigning the payload
		// wholesale made every field it did NOT state disappear: model,
		// provider and title all cleared by a reattach that mentioned a cwd
		// and a surface. An agent then reads its own row, copies the gaps
		// forward, and the board slowly forgets who its agents are. Reported
		// from live use by an agent that had reattached three times in eleven
		// hours and noticed its own model going stale.
		//
		// `update` already had the right rule. mergeIdentity fills what was
		// stated and keeps what was not, and it moves the location group
		// together so an agent that MOVED does not keep the repository it
		// used to be in. Three call sites had the replacing version and one
		// had the merging one, which is this repository's most expensive
		// recurring shape: a rule applied at one site and not its siblings.
		l.mergeIdentity(op.Agent)
	}
	// THE SAME ACTIVATION RULE AS THE OTHER TWO PATHS. Recovering through a
	// retained session id after the row had moved on to another thread put
	// the current session back and kept the other thread's process: when
	// that process exited the sweep retired the recovered agent. Found by
	// the pre-release review, round forty-eight. GATED, like the other two:
	// a v0.0.6 reattach with a new alias and no pid kept the recorded
	// process, and replaying it under the new rule rebuilt a different one.
	// Found by the pre-release review, round forty-nine.
	switch {
	case op.V7Semantics:
		l.takeActivation(op)
	case op.PID != 0:
		l.PID, l.ProcStart = op.PID, op.ProcStart
	}
	s.dropTakenSession(op, l)
	l.bindHarnessSessionAs(op.SessionAlias, op.SessionGuessed, op.V7Semantics)
	l.currentFrom(op, held)
	// LEDGERED, like every other transition. A branch that rotates a token and
	// returns no events never advances the serial, so the engine never writes it
	// down and replay does not reattach: after a restart the agent is stale
	// again, the new token does not work, and the OLD one comes back to life.
	s.recordSeatHold(op, l, "session_id")
	evs := []Event{{Type: "agent.reattached", Agent: l.ID, Data: map[string]any{
		"via": "session_id",
	}}}
	serial := s.finish(&evs, now)
	return Result{
		"agent_id": l.ID, "token": l.Token, "serial": serial,
		"reattached": true, "via": "session_id",
		"session_id": l.SessionID,
	}, evs
}

// pickReattachTarget chooses WHICH row a session id recovers, deterministically.
//
// ANY ID THE AGENT ANSWERS TO, not only its primary one. An agent goes by
// several: the bridge derives one, and a harness that names its own thread
// contributes another as an alias. Codex sends `threadId` in `_meta` on every
// call, so for a codex agent the identifier that identifies it is almost always
// the alias, and matching the primary alone made that the one id which would
// NOT recover it.
//
// AND DORMANT, which is where a persistent agent waits. The old test admitted
// active and stale; `stale` is where an EPHEMERAL agent lands when its lease
// lapses, and `dormant`, its persistent equivalent, was simply absent. Harmless
// while persistent agents were rare and held nonces their operators chose, and
// not harmless since persistent became the default.
//
// DETERMINISTIC, which the loop this replaced was not. It ranged over s.Agents
// and took the first match, and Go randomises map iteration. Two rows can match
// one reattach: a name that comes back is suffixed in the ID and keeps the NAME,
// so `bridgekind` and `bridgekind-3` are both named "bridgekind", and both can
// hold one thread, the first as an alias and the second as its primary. Which
// recovered was then a coin flip, and a coin flip inside the fold breaks
// state == fold(ledger): one ledger replays to different boards on different
// runs. Observed on this board within a minute of widening the match, which is
// what turned a collision from exotic into ordinary.
//
// The order is a preference, not a tie-break dressed up as one:
//
//   - a PRIMARY session id beats an alias. The primary is the id this row
//     registered under; an alias is another name it also answers to.
//   - then the liveliest status. A row still answering is likelier to be the
//     session in front of us than one that stopped days ago.
//   - then the lowest id, which decides nothing and only makes the answer
//     stable. Reaching it means two rows are indistinguishable on everything
//     that matters, and arbitrary-but-repeatable beats arbitrary.
func (s *State) pickReattachTarget(op *Op) *Agent {
	rank := map[AgentStatus]int{StatusActive: 0, StatusStale: 1, StatusDormant: 2}
	var out []*Agent
	for _, l := range s.Agents {
		// THE HISTORICAL RULE FOR HISTORICAL OPS. Matching an alias or a
		// dormant row is v0.0.7 behaviour, and this is the fold: an op written
		// under v0.0.6 that found no primary-id match created a sibling, and
		// every later op in that ledger names the sibling. Replaying it with
		// the wider match reattaches the original instead, the sibling never
		// exists, and the next op that authenticates as it fails: the daemon
		// refuses its own history. Found by the pre-release review, which is
		// the third time this repository has been caught widening Apply.
		if !op.V7Semantics {
			if l.SessionID != op.SessionID || l.Status == StatusDormant {
				continue
			}
		}
		if _, eligible := rank[l.Status]; !eligible || !reattachable(l, op) {
			continue
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if pa, pb := a.SessionID == op.SessionID, b.SessionID == op.SessionID; pa != pb {
			return pa
		}
		if rank[a.Status] != rank[b.Status] {
			return rank[a.Status] < rank[b.Status]
		}
		return a.ID < b.ID
	})
	return out[0]
}

// reattachable says whether a row is one this register may recover: the
// same name and session, a credential the agent did not choose, and on the
// caller's machine.
//
// A CREDENTIAL THE AGENT CHOSE, not merely one it holds. Since v0.0.7 every
// registration gets a nonce whether it asked or not, so reading this as
// "holds a nonce" refused everybody and turned every returning agent into a
// sibling that cannot read its predecessor's mail.
//
// AND ON THIS MACHINE. `host-<ppid>` repeats across computers and people
// name agents by role, so two machines each running a "reviewer" under
// host-12345 is ordinary, and the second's plain register recovered the
// first's row: token rotated out from under it, mailbox taken. Same rule as
// the hook lookups (hookOnHost): a row or an op that recorded no host keeps
// the old answer, and no shipped register carries one, so no ledger replays
// differently. Round eighteen of the pre-release review.
func reattachable(l *Agent, op *Op) bool {
	if l.reattachRequiresNonce() {
		return false
	}
	if l.Name != op.Name || !l.holdsSession(op.SessionID) {
		return false
	}
	return op.Agent == nil || hookOnHost(l, op.Agent.HostID)
}

// ReattachTarget is the row a session-id register would recover, or nil.
//
// Exported for the ingress guard, which used to carry its OWN copy of this rule
// and fell behind it: the fold began recovering rows with minted nonces and
// dormant rows, the guard still required an empty nonce and an active row, and
// an agent that had lost its context was refused with E_SESSION_TAKEN before
// the recovery it was entitled to could run. One rule, one implementation;
// found by the pre-release review. Selection only, nothing mutates.
func (s *State) ReattachTarget(op *Op) *Agent {
	if op.SessionID == "" || op.Nonce != "" {
		return nil
	}
	return s.pickReattachTarget(op)
}

// ReattachBySessionIDForTest exposes the decision to engine tests, which own the
// fixtures for who may recover whom. Exported for that and nothing else: the
// live path reaches it through applyRegister.
//
// THE CALLER HANDS IT THE CLOCK, as every other entry into the fold does.
// This read time.Now() itself, which is rule 1's exact prohibition sitting
// in a non-test file of this package. Harmless in effect, because nothing
// replays through it, and not harmless as a precedent: the purity guard
// that was added to make the rule checkable allows `time` for the values
// the fold is HANDED, so a clock call here is the one thing an import list
// cannot see. Found by the pre-release review, round fifty-eight, in the
// guard's own round.
func (s *State) ReattachBySessionIDForTest(op *Op, now time.Time) (Result, []Event) {
	return s.reattachBySessionID(op, now)
}

// dropTakenSession removes a session id from the row the ingress recorded as
// losing it, before this agent takes it.
//
// ONE PLACE, called before every bind. The first version of this repair was
// written inline at one of six sites that bind an alias, and check_in, the
// call every agent keeps making, binds at a different one; the test written
// for it failed on exactly that. Two stated holders of one id is a coin flip
// on every hook, so every path that can take an id has to drop it from the row
// that lost it. Read from the op and never re-decided: the ingress saw that
// the holder was not active and wrote its name down; ops written before that
// field existed on these kinds carry nothing here and replay unchanged.
//
// BOTH FIELDS, FROM EVERY HOLDER. An op carries a session id in two places,
// the primary session_id a caller states and the alias the daemon joins at
// ingress, and the ingress vets both into the one SessionTakenFrom. The
// second version of this dropped only the alias, so a nonce recovery that
// stated a session_id took it and left the old holder holding it too. The
// third dropped both, from the one row the record named, and the two ids can
// come from two rows: the primary from a dormant A and the alias from a
// dormant B, and whichever admission wrote last named one of them. The record
// says the ingress ran and found every holder claimable; WHO held what is the
// state's to say, and the state is replayed. So every other row loses both.
// Dropping an id a row does not hold is nothing. Found by the pre-release
// review, rounds six and seven.
//
// EACH BINDING ON ITS OWN AUTHORITY. The ingress vets a thread-shaped
// session_id and the alias; a synthetic session_id (`host-1234`) is not
// vetted, and "every other row loses both" let a register that carried a
// dormant peer's thread as its alias strip an ACTIVE peer's synthetic id
// as well, so that peer's hooks resolved to the newcomer. A row loses an id
// when the ingress named it, when it is not active, or when it only guessed
// the id; an active row's stated binding that nobody vetted stays. Found by
// the pre-release review, round twenty-two.
func (s *State) dropTakenSession(op *Op, l *Agent) {
	if op.SessionTakenFrom == "" && op.SessionAliasTakenFrom == "" {
		return
	}
	taker := takerHost(op, l)
	for _, id := range sortedKeys(s.Agents) {
		prev := s.Agents[id]
		if l != nil && prev.ID == l.ID {
			continue
		}
		// AND NOT A ROW ON ANOTHER COMPUTER. The ingress chooses the
		// holder that yields on the CALLER'S machine (round twenty-one);
		// the drop visited every row and took the id from any that was
		// not active, so a register on machine A that legitimately took
		// A's dormant holder stripped B's synthetic binding too, and B's
		// hooks and guard resolved to nobody. Positive evidence of two
		// computers only: a row that stated no host, and every board
		// written before the field existed, loses the id exactly as it
		// did. Round forty of the pre-release review.
		if onAnotherMachine(taker, prev) {
			continue
		}
		for _, sid := range []string{op.SessionID, op.SessionAlias} {
			if sid == "" || !prev.holdsSession(sid) {
				continue
			}
			// BY TOKEN AS WELL AS BY NAME. The ingress records ONE row a take
			// came from, and a register that states a primary held by a
			// dormant row and carries an alias held by the caller's own row
			// takes both: the dormant row was named, the caller's was not,
			// and the alias stayed on both, two active holders of one thread
			// with hooks resolving to either. The caller's token names its
			// row as surely as the ingress does. Found by the pre-release
			// review, round forty-eight.
			// RECORDED, NOT INFERRED. The first cut read the caller's token
			// here, which is not ledgered, so replay could not repeat the
			// drop. The ingress records the alias's holder in its own field.
			if op.namesHolderOf(sid, prev.ID) || prev.Status != StatusActive || prev.GuessedSession(sid) {
				prev.dropSession(sid)
			}
		}
	}
}

// takerHost is the machine the take is being made from: the one THIS
// ACTIVATION is on when the op carries it, else where the row taking the
// id was last seen. "" when nothing said, which keeps every old board's
// behaviour.
//
// THE OP FIRST, because an agent moves. This read the row first, and a
// resume runs the drop before the activation's identity is merged, so an
// agent coming back on machine B still looked like one on machine A: the
// ingress authorised the take on B and the fold then skipped B's holder
// as another computer's, leaving two rows there holding one id. An op
// that carries an identity got it from the connection (mergeIdentity's
// rule), so it is the better authority on where the caller is now. Round
// forty-one of the pre-release review, on round forty's own fix.
func takerHost(op *Op, l *Agent) string {
	if op.Agent != nil && op.Agent.HostID != "" {
		return op.Agent.HostID
	}
	if l != nil && l.Agent != nil {
		return l.Agent.HostID
	}
	return ""
}

// onAnotherMachine is positive evidence that a row belongs to a computer
// other than the one taking the id, in the three-valued shape the rest of
// the fold uses: unknown is not difference.
func onAnotherMachine(taker string, prev *Agent) bool {
	if taker == "" || prev == nil || prev.Agent == nil || prev.Agent.HostID == "" {
		return false
	}
	return prev.Agent.HostID != taker
}

// namesHolderOf reports whether the op's recorded takes name holder as the
// row sid was taken from.
//
// EACH FIELD OVER ITS OWN ID. SessionTakenFrom is the primary's authority;
// the alias answers to SessionAliasTakenFrom, and to SessionTakenFrom only on
// an op written before that field existed, which recorded alias takes there.
// One field over both ids let a newcomer that reclaimed a guessed alias take
// the owner's stated primary with it. Found by the pre-release review, round
// fifty-five.
func (op *Op) namesHolderOf(sid, holder string) bool {
	switch {
	case sid == op.SessionID && sid != op.SessionAlias:
		return holder == op.SessionTakenFrom
	case sid == op.SessionAlias && op.SessionAliasTakenFrom != "":
		return holder == op.SessionAliasTakenFrom
	default:
		return holder == op.SessionTakenFrom
	}
}
