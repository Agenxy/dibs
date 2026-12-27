// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// resumeWork is what a live resume would CHANGE, and whether it owes the row
// its nonce back. Split from resumeLiveAgent because that function had grown
// past what one reader can hold: this half is a list of independent reasons a
// resume is not the response-loss retry it was originally written for, each
// one paid for by its own defect, and it reads better as the list it is.
//
// held is computed here and returned, because currentFrom needs the answer as
// it was BEFORE anything mutated (round forty-four).
func (l *Agent) resumeWork(op *Op) (held, changed, restoreNonce bool) {
	alias := op.SessionAlias
	// A return to a thread bound earlier is a change: nothing in the sets
	// moves, and the activation to wake does. Found by the pre-release review,
	// round eight.
	held = op.SessionID != "" && l.holdsSession(op.SessionID)
	changed = alias != "" && (!l.holdsSession(alias) || l.GuessedSession(alias))
	// A STATED session_id IS A CHANGE TOO (round thirteen), and so is any op
	// that would leave a different session current (round eight). Asked of
	// the fold's own rule rather than field by field: an identical retry
	// stating a synthetic primary beside a thread alias read as a change on
	// every call, because the primary is never the current session while
	// the thread is, and was ledgered every time. Found by the pre-release
	// review, round fifty-seven.
	changed = changed || (op.SessionID != "" && l.SessionID != op.SessionID)
	changed = changed || l.currentAfter(op, held) != l.CurrentSession
	// A GUESS CONFIRMED IS A CHANGE. A stated session_id that the row already
	// held as an inference left the guess standing, so another agent's
	// metadata could still take the active session. Found by the pre-release
	// review, round fourteen.
	changed = changed || (op.SessionID != "" && l.GuessedSession(op.SessionID))
	// A STATED PROCESS IS A CHANGE. A bridge that restarted inside the TTL
	// under the same session id stated its new pid, and this path never
	// applied one: the row kept the dead bridge's pid, the next liveness
	// sweep found it dead, and the agent that had just registered was
	// retired with its claims released. Found by the pre-release review,
	// round forty-three.
	changed = changed || (op.PID != 0 && op.PID != l.PID)
	// A NONCE TO PUT BACK IS ITSELF A CHANGE. Archival blanks Agent.Nonce and
	// keeps the nonce INDEX, so a v0.0.6 row recovered into an ACTIVE state
	// reaches this path carrying no nonce, and the restoration lived only in
	// the dormant branch of applyRegister. An agent that keeps working stays
	// live and therefore stays on this path: AgentIdentity returns "" forever
	// and the role dibs.toml grants it can never reconcile, which is the exact
	// harm Op.RestoreNonce was added to repair, reachable by the one route it
	// did not cover. Found by the pre-release review, round seventy.
	//
	// Folded into `changed` rather than done quietly, because it IS replayable
	// state: an op that changes state without advancing the serial is the
	// invariant this repository guards hardest, and the engine ledgers exactly
	// when the serial moves.
	//
	// GATED on the recorded decision, like the other site. Historical ops carry
	// no RestoreNonce, so this is false for every one of them and a v0.0.6
	// ledger replays to precisely what it did before.
	restoreNonce = op.RestoreNonce && l.Nonce == "" && op.Nonce != ""
	changed = changed || restoreNonce
	// A DIFFERENT IDENTITY IS A CHANGE. Every reason above is about where the
	// agent is running; none was about WHO it says it is, so a re-register that
	// corrected its cwd, or arrived carrying a host id the server had derived
	// for it for the first time, matched nothing here and was answered with the
	// old row and `resumed: true`. Issue #78, reported from a live board for
	// cwd; measured again the hour host_id shipped. takeActivation takes the
	// identity when a SESSION moves, which is right and is not this case.
	//
	// GATED, because the ledgered half of this path already dropped the
	// identity and those ops are on disk. See Op.TakeIdentity.
	changed = changed || l.identityDiffers(op)
	return held, changed, restoreNonce
}

// identityDiffers reports whether a flagged op carries an identity the row
// does not have. Whole-value, because AgentInfo is all strings and the server
// rebuilds every field at ingress: a difference anywhere is a new statement.
func (l *Agent) identityDiffers(op *Op) bool {
	if !op.TakeIdentity || op.Agent == nil {
		return false
	}
	return l.Agent == nil || *l.Agent != *op.Agent
}

// resumeLiveAgent answers a register whose nonce matched an agent that is still
// active and was last heard from inside one TTL.
//
// Extracted from applyRegister because it is a decision with two cases that
// look identical from outside and are not, and because the file it lived in had
// reached the length where nobody reads the branch they are not looking for.
func (s *State) resumeLiveAgent(l *Agent, op *Op, now time.Time) (Result, []Event) {
	// A RESUME MAY BE CARRYING A THREAD ID NOBODY HAD.
	//
	// This branch was written as a response-loss retry: the same nonce arriving
	// twice inside one TTL is the client repeating a call whose answer it never
	// saw, so it returns the original result and changes nothing. Correct for
	// that case.
	//
	// It is not the only case that lands here. An agent that is still active and
	// re-registers at the start of an activation, which is what `dibs://skills`
	// tells every agent to do, comes back `resumed` too, and it may be doing so
	// from a session the board has never seen. Codex puts `threadId` in `_meta`
	// on every call and that id is the one `codex exec resume` takes, so this is
	// exactly where a returning agent hands over the only thing that makes it
	// wakeable. Dropping it left the agent reachable only while it kept making
	// other calls: register, then stop, and nothing could start it again.
	//
	// Measured on this board: fifteen of twenty-nine persistent agents had a
	// wake command for their harness and no thread for it to name, including one
	// that had registered that morning.
	//
	// GATED ON THE RECORDED DECISION, and on the alias being NEW. Binding is a
	// replayable state change, so it has to advance the serial and be ledgered
	// (SPEC §2); doing that unconditionally would make replay of a v0.0.6 ledger
	// advance the serial where the original fold did not, and every serial after
	// it would disagree with what the ledger records. Same hazard, same gate, as
	// the two repairs V7Semantics already covers.
	// NEW, OR NO LONGER A GUESS. Binding only a new alias left one the daemon
	// had inferred marked as guessed after its owner named it outright, so a
	// stranger could still reclaim it. bindHarnessSessionAs upgrades the
	// provenance; the gate has to let it run for that case too. Found by the
	// pre-release review, round two.
	held, changed, restoreNonce := l.resumeWork(op)
	if op.ReattachParentCreated != 0 && !changed {
		s.applyReattachVouch(l, op)
		s.recordSeatHold(op, l, "resume")
		evs := []Event{{Type: "agent.resumed", Agent: l.ID, Data: map[string]any{"via": "nonce"}}}
		serial := s.finish(&evs, now)
		return Result{"agent_id": l.ID, "token": l.Token, "serial": serial, "resumed": true}, evs
	}
	if op.V7Semantics && changed {
		s.applyReattachVouch(l, op)
		if restoreNonce {
			l.Nonce = op.Nonce
		}
		if l.takeActivation(op) {
			// A NEW ACTIVATION RE-ARMS THE AWARENESS GATE, as the other two
			// recovery paths do: a same-nonce register inside the TTL that
			// moved the row to a new session kept the previous activation's
			// acknowledgement, and the new one could claim without a
			// check_in. Found by the pre-release review, round fifty-seven.
			l.AckedSerial = 0
		}
		// AND THE CREDENTIAL ROTATES WITH THE ACTIVATION.
		//
		// This branch is the one that recognises a real MOVE: it re-arms the
		// awareness gate, takes the process, and repoints every session
		// binding at the new activation. It returned the row's EXISTING token
		// while doing all of that, so the session the agent had just left kept
		// a working credential: the previous holder could still read the
		// mailbox, still act in whatever role the row carries, and its next
		// check_in moved the wake routing back to itself. SECURITY.md promises
		// the previous token is revoked on register, reattach and resume, and
		// on this path it was not.
		//
		// The retry above keeps its token deliberately, and must: an identical
		// registration arriving twice is one call whose answer was lost, and
		// handing back a new credential there would revoke the one the caller
		// is already using. That case does not reach here, because nothing
		// changed. Found by the pre-release review, round seventy-nine.
		rotated := op.NewToken != "" && l.Token != op.NewToken
		if rotated {
			l.Token = op.NewToken
		}
		// THE IDENTITY, whether or not the session moved. takeActivation above
		// applied it on a move and left it on every other kind of change, so a
		// register whose pid moved and whose cwd was corrected in the same call
		// took the pid and dropped the cwd. Same gate as the reason it counts
		// as a change at all.
		if l.identityDiffers(op) {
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
		s.dropTakenSession(op, l)
		if op.SessionID != "" {
			l.SessionID = op.SessionID                                         // the new session owns it now
			l.GuessedSessions = withoutString(l.GuessedSessions, op.SessionID) // stated now
		}
		l.bindHarnessSessionAs(op.SessionAlias, op.SessionGuessed, op.V7Semantics)
		l.currentFrom(op, held)
		// A LEDGERED activation is durable evidence of life. Without this the
		// engine touched only its transient seen map, and a restart just past
		// the old TTL booted the agent stale despite a registration on disk
		// seconds old. Found by the pre-release review, round three.
		l.LastCoordination = now
		s.recordSeatHold(op, l, "resume")
		evs := []Event{{Type: "agent.resumed", Agent: l.ID, Data: map[string]any{
			"via": "nonce", "session_bound": true,
		}}}
		serial := s.finish(&evs, now)
		result := Result{
			"agent_id": l.ID, "token": l.Token, "serial": serial,
			"resumed": true,
		}
		if rotated {
			result["token_rotated"] = true
		}
		return result, evs
	}
	return Result{
		"agent_id": l.ID, "token": l.Token, "serial": s.Serial,
		"resumed": true,
	}, nil
}

// takeActivation records the process and location a resume states.
//
// A NEW ACTIVATION IS A NEW PROCESS. The resume moved the row to the new
// session and kept the pid and working directory of the activation that had
// ended: the next liveness sweep found that process dead and retired the
// agent that had just come back, and the board placed it where it used to
// be. What the op states is taken; a pid it does not state is unknown when
// the session moved, and kept when it did not, because the same session is
// the same process. Found by the pre-release review, round forty-three.
//
// A NEW THREAD IS A NEW ACTIVATION TOO. The bridge fills the alias from the
// harness's thread metadata and may state no session id at all, and this
// returned early on an empty session id: the thread moved, the row reported
// resumed, and the old process and location stayed. Found by the pre-release
// review, round forty-five.
// It reports whether the op moved the row to a new activation.
func (a *Agent) takeActivation(op *Op) bool {
	if op.PID != 0 {
		a.PID, a.ProcStart = op.PID, op.ProcStart
	}
	// AND A RETURN TO A THREAD BOUND EARLIER. Threads A, B, A: the third is
	// a return, the row still holds A, and "not yet held" read it as the
	// same activation as B, so B's process stayed on the row and A's stated
	// location was discarded. The activation is the CURRENT session; a
	// thread that is not it is a move, whether or not the row has seen it
	// before. Found by the pre-release review, round forty-seven.
	// A stated id the row did not have is a move. A stated THREAD that is
	// not the current session is a move too, even when the row holds it as
	// its primary: recovered through a retained thread A after the hooks
	// had moved the row to B is a return to A. The bridge's own non-thread
	// id, equal to the primary, is the activation the row is in.
	stated := op.SessionID
	movedSession := stated != "" && (stated != a.SessionID ||
		(LooksLikeThreadID(stated) && a.CurrentSession != "" && stated != a.CurrentSession))
	movedThread := LooksLikeThreadID(op.SessionAlias) && op.SessionAlias != a.CurrentSession
	if !movedSession && !movedThread {
		return false
	}
	if op.PID == 0 {
		a.PID, a.ProcStart = 0, 0
	}
	if op.Agent != nil {
		// MERGED HERE TOO, and this is the site that actually fires.
		//
		// The other three were found by grepping for the assignment and this
		// one was found by the test still failing after all three were fixed,
		// which is the honest order to record. takeActivation is the path a
		// session MOVE takes, and a session move is the event the whole report
		// was about: the three that looked like the answer were the three that
		// were not on the path.
		a.mergeIdentity(op.Agent)
	}
	return true
}

// Generation-aware idempotent retry (SPEC §5): same resume_id returns the
// original token iff the generation is unchanged; else superseded.
//
// AND ONLY WHILE THE ROW STILL HOLDS THAT TOKEN. Archival clears the
// token and leaves the activation alone, so a resume retried after the
// agent was archived (StaleGrace after dormancy for an ephemeral one,
// well inside DedupWindow) matched on the activation, answered
// "resumed: true" with a token the board had stopped tracking, and left
// the row archived: the next call failed E_BAD_TOKEN and named the very
// recovery that had just reported success. A record whose token is gone
// is not a replay; it falls through to a fresh activation. Ungated for
// the reason the archived branch above is: the replay branch advances
// no serial, so no ledger holds a resume that took it. Round sixteen of
// the pre-release review.
func (s *State) resumeRetryReceipt(l *Agent, op *Op) Result {
	id := l.ID
	if rec, exists := s.Dedup[dedupKey(id, op.ResumeID)]; exists {
		switch {
		case rec.Activation != l.Activation:
			return Result{"agent_id": id, "superseded": true, "activation": rec.Activation}
		case l.Token == rec.Token:
			return Result{
				"agent_id": id, "token": rec.Token, "activation": l.Activation,
				"serial": s.Serial, "resumed": true,
			}
		}
	}
	return nil
}

// applyResume is the explicit activation op for standing roles (SPEC §5):
// a complete activation boundary: atomic wake + rotation at one serial.
func (s *State) applyResume(op *Op, now time.Time) (Result, []Event, error) {
	if op.Nonce == "" || op.ResumeID == "" {
		return nil, nil, errf("E_BAD_NONCE", "resume requires nonce and resume_id", "missing nonce or resume_id")
	}
	id, ok := s.Nonces[op.Nonce]
	if !ok {
		return nil, nil, errf("E_BAD_NONCE", "check the nonce; if lost, register a new agent", "unknown nonce")
	}
	l := s.Agents[id]
	// ARCHIVED RESUMES, and this used to refuse it with "register a new one".
	//
	// The advice was worse than the refusal. Registering a new agent forks a
	// SIBLING: a second row under a name the board still holds, whose mailbox is
	// empty while the original's sits full and unread, which SKILLS.md names as
	// the way a standing role loses its mail. The correct recovery was already
	// available, one call away, and this sent people past it.
	//
	// Nothing was missing. s.Nonces resolved the nonce to this row, so the row
	// is here; retention keeps it and its mailbox for ArchiveRetention for the
	// express purpose of letting it come back; and archiving is a TIMER, five
	// minutes plus thirty for an ephemeral agent, not a decision anyone made.
	// The only thing standing between the credential and the mailbox it opens
	// was this branch.
	//
	// UNGATED, deliberately. Relaxing a refusal cannot rewrite history: an op
	// that returns an error never advanced the serial and was never ledgered, so
	// no ledger contains a resume of an archived agent for replay to reinterpret.
	// That reasoning holds only for refusals, and anything changing what an
	// ACCEPTED op did still needs a flag on the op.
	if l == nil {
		return nil, nil, errf("E_NO_AGENT", "the agent was purged after its retention "+
			"window; register a new one", "agent for nonce is gone")
	}
	if l.Status == StatusClosed {
		return nil, nil, errf("E_AGENT_CLOSED", "register a new agent", "agent %s is closed", id)
	}
	if retry := s.resumeRetryReceipt(l, op); retry != nil {
		return retry, nil, nil
	}
	// A RESUME IS AN ACTIVATION IN A NEW SESSION, and this bound none of it.
	//
	// The op named `resume` was the one path that rotated the token, bumped the
	// activation and left every session binding pointing at the session the
	// agent had just LEFT. Register in A, resume from B, and the bridge in B
	// opens its subscription successfully while the daemon withholds the inbox
	// from it, correctly, because the row still belongs to A; the daemon's own
	// wake routes still name A too. So the agent is awake, subscribed, and
	// unreachable until some later call happens to rebind it. Every other
	// recovery path takes the activation, and this one is the one an agent is
	// told to use.
	//
	// held is read BEFORE anything moves, which is what currentFrom needs
	// (round forty-four). GATED, like the rest of this cycle's fold changes:
	// v0.0.6 resume ops bound nothing, and rebinding them on replay would move
	// sessions that history never moved.
	if op.V7Semantics {
		held := op.SessionID != "" && l.holdsSession(op.SessionID)
		s.dropTakenSession(op, l)
		if op.SessionID != "" {
			l.SessionID = op.SessionID
			l.GuessedSessions = withoutString(l.GuessedSessions, op.SessionID)
		}
		l.bindHarnessSessionAs(op.SessionAlias, op.SessionGuessed, op.V7Semantics)
		l.currentFrom(op, held)
	}
	// COMING BACK FROM ARCHIVED, which nothing used to do from here.
	//
	// The row keeps ArchivedAt, and retention counts from it, so leaving it set
	// on a row that is about to be active is a timestamp saying the agent was
	// retired at a moment it demonstrably was not. gc only looks at rows whose
	// status is archived, so this is not live today; it is the shape of thing
	// that becomes live the first time somebody writes a rule from the field.
	//
	// The nonce goes back on the row with it. s.Nonces resolved op.Nonce to this
	// id a few lines up, so the credential is proven and the row is the only
	// place it was missing: archiving before KeepArchivedNonce cleared the field
	// and kept the index, and an active row with no nonce is what the engine's
	// guard against recovering a privileged row without one refuses. Narrowed to
	// the archived case on purpose, because that is the state no ledgered resume
	// has ever been applied against, so nothing in any history changes meaning.
	if l.Status == StatusArchived {
		l.ArchivedAt = time.Time{}
		l.Nonce = op.Nonce
	}
	l.Token = op.NewToken
	l.Activation++
	l.PID, l.ProcStart = op.PID, op.ProcStart
	// The machine this activation is on, when the ingress stated it. Only
	// then: no resume on disk before this carried an identity, so replay
	// applies exactly what it did, and an op that carries one is one the
	// ingress derived from the connection (mergeIdentity's rule).
	if op.Agent != nil {
		l.mergeIdentity(op.Agent)
	}
	l.Status, l.StaleReason = StatusActive, ""
	l.StaleSince, l.DormantSince = time.Time{}, time.Time{}
	l.AckedSerial = 0 // gate re-arms per activation
	s.Dedup[dedupKey(id, op.ResumeID)] = &DedupRec{
		Agent: id, ID: op.ResumeID, Activation: l.Activation, Token: op.NewToken, At: now,
	}
	l.LastCoordination = now
	s.recordSeatHold(op, l, "resume")
	evs := []Event{{Type: "agent.resumed", Agent: id, Data: map[string]any{"activation": l.Activation}}}
	serial := s.finish(&evs, now)
	return Result{
		"agent_id": id, "token": op.NewToken, "activation": l.Activation,
		"serial": serial,
		"gate":   "call check_in before declare or claim",
	}, evs, nil
}
