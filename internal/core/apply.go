// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// boundStrings rejects the first oversized element, naming it by index so the
// caller can find it in a list of sixteen.
func boundStrings(max int, what string, vals []string) error {
	for i, v := range vals {
		if len(v) > max {
			return errTooLarge(what+"["+itoa(i)+"]", max)
		}
	}
	return nil
}

// Op kinds.
const (
	OpRegister           = "register"
	OpResume             = "resume"
	OpWake               = "wake"
	OpActivityCheckpoint = "activity_checkpoint"
	OpAckBoard           = "check_in"
	OpUpdate             = "update"
	OpBindSession        = "bind_session"
	OpSignOff            = "sign_off"
	OpHeartbeat          = "heartbeat"
	OpSetSlot            = "declare"
	OpClearSlot          = "undeclare"
	OpSendMessage        = "send"
	OpRespond            = "respond"
	OpAckMessage         = "ack"
	// OpRefreshSessionProcess records a verified PID and its current session
	// together. A distinct kind prevents an older reader from treating this
	// as a primary binding or an acknowledgement of the board.
	OpRefreshSessionProcess = "refresh_session_process"
	OpAntigravityBinding    = "antigravity_binding"
	// OpOutcomeRead records that the SENDER of a message has read its verdict.
	// Written by the engine when read_mail hands an asker a terminal message
	// of its own, for the reason mark_delivered is written when a recipient
	// pulls a body: the fact decides what an agent is told after a restart,
	// so it has to be in the fold. Issue #76.
	OpOutcomeRead          = "outcome_read"
	OpInitializeReviewRead = "initialize_review_read"
	OpClaim                = "claim"
	OpRelease              = "release"
	OpSweep                = "sweep"
	OpMarkDelivered        = "mark_delivered"
	OpPutBlob              = "put_blob"
	OpGrantRole            = "grant_role"
	OpPrune                = "prune"
	OpMergeAgents          = "merge_agents"
	// OpPruneOwn is an agent tidying up after ITSELF: its own record, or a
	// child it vouched for. A new kind rather than a token-bearing prune,
	// because the ownership rule below has to live in Apply (it depends on
	// state, which Admit cannot see) and a rule added to Apply is retroactive:
	// it would be applied to ops that older code already accepted. No ledger
	// anywhere contains this kind, so there is nothing to be retroactive about.
	OpPruneOwn = "prune_own"
	// OpAdoptAgent moves an abandoned agent's mail onto a live one.
	//
	// An agent that registered with neither a nonce nor a session id cannot be
	// reattached by anybody, ever: both recovery paths key on one of those. Its
	// mailbox then keeps accepting mail that no one can read. That is not a
	// hypothetical: it happened on this project's own board, where six messages
	// sat unreadable behind an identity nobody could become, and the hint shown
	// at that exact moment named `merge_spaces`, which takes SPACE ids and would
	// have failed with E_NO_SPACE.
	//
	// Deliberately not an agent-to-agent power. Taking another agent's mail is
	// the definition of the thing Dibs must never allow, so the caller is
	// authorised outside the fold (see Op.AdoptAuthorised) by the one party
	// entitled to decide: the human at the machine, or somebody they promoted.
	// OpHostRenamed records that one computer is now known by another id:
	// every row and claim carrying the old one is this machine's still.
	//
	// A machine that ran Dibs before joining the fleet answers by an id it
	// minted, and adopting its Supgang identity renames it under rows and
	// claims that already exist. The fold reads two ids as two machines,
	// so its own agents read as remote and two of them could take an
	// exclusive claim on the same path. Recognising the old id at ingress
	// (Engine.SetHostAliases) fixes what ARRIVES; this fixes what is
	// already there. Ledgered, with both ids on the op, so replay makes
	// the same substitution. A new kind, never a widened meaning for an
	// old one: no ledger holds this, so there is nothing to be retroactive
	// about. Round thirty-six of the pre-release review.
	OpHostRenamed = "host_renamed"
	OpAdoptAgent  = "adopt_agent"
	// OpClaimCoordinator is the bootstrap: the agent that started this daemon
	// takes the coordinator role by presenting a secret only the daemon's own
	// data directory holds.
	OpClaimCoordinator = "claim_coordinator"
	// OpVouchChild is how a parent proves it really is spawning a subagent.
	OpVouchChild                = "vouch_child"
	OpForceRelease              = "force_release"
	OpSetRestartSetting         = "set_restart_setting"
	OpSetFullBoardSetting       = "set_full_board_setting"
	OpSetDesktopApprovalSetting = "set_desktop_approval_setting"
	OpAppRestartObserved        = "app_restart_observed"
	OpReadAppRestart            = "read_app_restart"
	OpContactEscalate           = "contact_escalated"
	OpMailboxFullEpisode        = "mailbox_full_episode"
	OpContactDiagnosed          = "contact_diagnosed" // Unknown to readers that cannot preserve a diagnosis.
	OpContactHosted             = "contact_hosted"    // Older readers must not redirect it to the person.
	OpContactJoin               = "contact_joined"    // Explicit diagnosed episode, including after its posting window.
	OpContactNotified           = "contact_notified"
	OpContactResolved           = "contact_resolved"
	OpStallNotified             = "stall_notified"
)

// Result is the caller-facing op result.
type Result map[string]any

// Apply executes op at time now. The ONLY mutation path; pure. On success
// with a non-nil event slice or a mutating kind, the engine ledgers the op.
func (s *State) Apply(op *Op, now time.Time) (Result, []Event, error) {
	// The ledger records wall time only. Process-local monotonic readings can
	// stop during sleep or disagree after a clock correction; using them here
	// makes live deadlines/retention differ from the same ops on cold replay.
	// Strip before BOTH comparisons and storage, through the one mutation door.
	now = now.Round(0)
	switch op.Kind {
	case OpRequireV17Features, OpRequireV19Features:
		return s.applyReaderFeatures(op, now)
	case OpInitializeReviewRead:
		return s.applyInitializeReviewRead(op, now)
	case OpAppRestartObserved:
		return s.applyAppRestartObserved(op, now)
	case OpRegister:
		return s.applyRegister(op, now)
	case OpResume:
		return s.applyResume(op, now)
	case OpSweep:
		return s.applySweep(op, now)
	case OpMarkDelivered:
		return s.applyMarkDelivered(op, now)
	case OpContactJoin:
		return s.applyContactJoin(op, now)
	case OpAntigravityApprovalContact:
		return s.applyAntigravityApprovalContact(op, now)
	case OpAntigravityApprovalCleared:
		return s.applyAntigravityApprovalCleared(op, now)
	case OpStalledWorkObserved:
		return s.applyStalledWorkObserved(op, now)
	case OpMailboxFullEpisode:
		return s.applyMailboxFullEpisode(op, now)
	case OpContactEscalate, OpContactDiagnosed, OpContactHosted:
		return s.applyContactEscalate(op, now)
	case OpContactNotified:
		return s.applyContactNotified(op, now)
	case OpContactResolved:
		return s.applyContactResolved(op, now)
	case OpGrantRole:
		// Admin-only: the engine admits this solely on the human's admin path,
		// so no agent token is consulted and no agent can promote itself.
		return s.applyGrantRole(op, now)
	case OpHostRenamed:
		// The daemon's own, at startup, before it serves: no token, like
		// the sweep. See applyHostRenamed.
		return s.applyHostRenamed(op, now)
	case OpPrune:
		// Admin-only, same path. Closing another agent is a human's call: an agent
		// that crashed cannot close itself, and no agent should be able to
		// evict a peer.
		return s.applyPrune(op, now)
	case OpMergeAgents:
		// Admin-only, same path, and for a stronger reason than prune's: this
		// redirects one agent's mail into another's mailbox. See applyMerge.
		return s.applyMerge(op, now)
	case OpGrantPermission, OpRevokePermission:
		// The human's, on the admin path, like grant_role. See relocate.go.
		return s.applyPermission(op, now)
	case OpRelocateByHuman:
		return s.applyRelocate(nil, op, now)
	}
	// Actor ops. Live path: token. Replay path: recorded Agent (engine blanks
	// Agent on ingress, so it cannot be forged).
	l := s.AgentByToken(op.Token)
	if l == nil && op.Token == "" && op.AgentID != "" {
		l = s.Agents[op.AgentID]
	}
	if l == nil {
		return nil, nil, ErrBadToken
	}
	if l.Status == StatusClosed {
		return nil, nil, errf("E_AGENT_CLOSED", "register a new agent", "agent %s is closed", l.ID)
	}
	op.AgentID = l.ID

	// Heartbeat on an active agent touches no replayable state (never
	// ledgered; the engine tracks the ephemeral lease). SPEC §2.
	if op.Kind == OpHeartbeat && l.Status == StatusActive {
		return Result{"ok": true, "agent_id": l.ID}, nil, nil
	}

	var res Result
	var evs []Event
	var err error
	switch op.Kind {
	case OpVouchChild:
		res, evs, err = s.applyVouchChild(l, op)
	case OpSpaceOpen:
		res, evs, err = s.applySpaceOpen(l, op, now)
	case OpSpaceRetitle:
		res, evs, err = s.applySpaceRetitle(l, op, now)
	case OpSpaceJoin:
		res, evs, err = s.applySpaceJoin(l, op, now)
	case OpSpaceLeave:
		res, evs, err = s.applySpaceLeave(l, op, now)
	case OpSpaceSubscribe:
		res, evs, err = s.applySpaceSubscribe(l, op, now)
	case OpSpaceExclusive:
		res, evs, err = s.applySpaceExclusive(l, op, now)
	case OpSpacePost:
		res, evs, err = s.applySpacePost(l, op, now)
	case OpSpaceAnnounce:
		res, evs, err = s.applySpaceAnnounce(l, op, now)
	case OpSpaceAck:
		res, evs, err = s.applySpaceAck(l, op, now)
	case OpSpaceForceRelease:
		res, evs, err = s.applySpaceForceRelease(l, op, now)
	case OpSpaceEvict:
		res, evs, err = s.applySpaceEvict(l, op, now)
	case OpSpaceMerge:
		res, evs, err = s.applySpaceMerge(l, op, now)
	case OpSpaceClose:
		res, evs, err = s.applySpaceClose(l, op, now)
	case OpSpaceAdmit:
		res, evs, err = s.applySpaceAdmit(l, op, now)
	case OpWake:
		res, evs, err = s.applyWake(l)
	case OpSetRestartSetting:
		res, evs, err = s.applyRestartSetting(l, op, now)
	case OpSetFullBoardSetting:
		res, evs = s.applyFullBoardSetting(l, op, now)
	case OpSetDesktopApprovalSetting:
		res, evs = s.applyDesktopApprovalSetting(l, op, now)
	case OpReadAppRestart:
		res, evs = s.applyReadAppRestart(l)
	case OpRelocate:
		res, evs, err = s.applyRelocate(l, op, now)
	case OpActivityCheckpoint:
		if op.MailboxSerials != nil {
			res, evs = s.applyAckBoard(l, op, now)
		} else {
			res, evs = s.applyContactCheckpoint(l, op) // LastCoordination below
		}
	case OpAckBoard:
		res, evs = s.applyAckBoard(l, op, now)
	case OpUpdate:
		res, evs, err = s.applyUpdate(l, op)
	case OpAntigravityBinding:
		res, evs := s.applyAntigravityBinding(l, op.SessionID, now)
		return res, evs, nil
	case OpRefreshSessionProcess:
		s.dropTakenSession(op, l)
		l.bindHarnessSessionAs(op.SessionID, false, op.V7Semantics)
		l.PID, l.ProcStart = op.PID, op.ProcStart
		res = Result{"ok": true}
		evs = []Event{{Type: "agent.updated", Agent: l.ID}}
	case OpBindSession:
		if op.BindIfUnbound && l.hasSessionBinding() {
			return Result{
				"ok": true, "agent": l.ID, "bound": false, "session_id": l.SessionID,
				"note": "already bound: an ambient repair binds only a row with no session",
			}, nil, nil
		}
		// A LEDGERED write, because it is a write.
		//
		// This lived on the engine's read path: BindSession mutated l.SessionID
		// inside e.query, outside any op, so nothing was appended and the binding
		// vanished on restart. The consequence is quiet and bad: lifecycle hooks
		// resolve an agent by session id, and a supplied-but-unmatched id
		// deliberately disables the cwd fallback, so after a restart mail stopped
		// being injected and the claim guard failed open. Nothing reported an
		// error; the wake path simply stopped waking anybody.
		// THE SIZE BOUND IS ADMIT'S, AND IT WAS REPEATED HERE.
		//
		// Apply is the fold. A bound checked here makes replay conditional on
		// TODAY's limit: lower MaxNameBytes in a later release and the daemon
		// refuses bind_session ops it accepted, fsynced and acknowledged under
		// the old one, and will not boot on its own ledger. Admit already
		// rejects an oversized session id at ingress, which is where a
		// restriction on what callers may DO belongs.
		//
		// The same mistake the announcement bound made, in the same shape, which
		// is why TestApplyFoldsWhateverAdmitRejects exists; its list did not
		// know about this op. It does now. Found by the pre-release review.
		// TAKEN, NOT SHARED. The ingress recorded whom this id was taken from;
		// without this the old holder kept it, and when it returned both rows
		// were active stated holders and a hook resolved by id order. Same
		// repair register already had, on the op that exists to bind. Found by
		// the pre-release review, round two.
		s.dropTakenSession(op, l)
		l.SessionID = op.SessionID
		// STATED NOW. The id may have been inferred for this agent earlier and
		// recorded as a guess, which a live claim may take even from an active
		// holder; an explicit bind that left it a guess confirmed nothing.
		// Found by the pre-release review, round seven.
		l.GuessedSessions = withoutString(l.GuessedSessions, op.SessionID)
		l.setCurrentSession(op.SessionID) // reported as bound, so it is the one to wake
		res = Result{"ok": true, "agent": l.ID, "session_id": l.SessionID, "bound": true}
		evs = []Event{{Type: "agent.updated", Agent: l.ID}}
	case OpClaimCoordinator:
		return s.applyClaimCoordinator(op, l, now)
	case OpPruneOwn:
		return s.applyPruneOwn(op, l, now)
	case OpAdoptAgent:
		return s.applyAdoptAgent(op, l, now)
	case OpSignOff:
		res, evs = s.applyClose(l, now)
	case OpHeartbeat: // unreachable when sleeping (wake precedes); no-op
		res, evs = Result{"ok": true, "agent_id": l.ID}, nil
	case OpSetSlot:
		res, evs, err = s.applySetSlot(l, op)
	case OpClearSlot:
		res, evs, err = s.applyClearSlot(l, op)
	case OpPutBlob:
		res, evs, err = s.applyPutBlob(l, op, now)
	case OpSendMessage:
		res, evs, err = s.applySend(l, op, now)
	case OpStallNotified:
		res, evs, err = s.applyStallNotified(l, op, now)
	case OpStalledWorkNotified:
		res, evs, err = s.applyStalledWorkNotified(l, op, now)
	case OpFinishedWakeNotified, OpFinishedWakeBatchNotified:
		res, evs, err = s.applyFinishedWakeNotified(l, op, now)
	case OpRespond:
		res, evs, err = s.applyRespond(l, op, now)
	case OpWithdrawMessage:
		res, evs = s.applyWithdraw(l, op, now)
	case OpQueueUpdate:
		res, evs, err = s.applyQueueUpdate(l, op, now)
	case OpAckMessage:
		res, evs, err = s.applyAckMessage(l, op, now)
	case OpOutcomeRead:
		res, evs, err = s.applyOutcomeRead(l, op)
	case OpClaim:
		res, evs, err = s.applyClaim(l, op, now)
	case OpRelease:
		res, evs, err = s.applyRelease(l, op)
	case OpForceRelease:
		res, evs, err = s.applyForceRelease(l, op)
	default:
		err = errf("E_BAD_OP", "use a supported operation; if this came from ledger replay, "+
			"report the unknown kind before changing history", "unknown op kind %q", op.Kind)
	}
	if err != nil {
		return nil, nil, err
	}
	// Convention: nil events = no state change (no serial, not ledgered);
	// non-nil (possibly empty) = changed. The engine ledgers iff the serial
	// advanced, so the two can never disagree.
	if evs == nil {
		return res, nil, nil
	}
	if op.Kind == OpRespond && op.RetainUntil != nil {
		if m := s.Messages[op.MsgSerial]; m != nil {
			m.RetainUntil = op.RetainUntil.UTC()
		}
	}
	// Background bridge evidence is not a model call. Old ops have the flag
	// unset and retain their durable coordination checkpoint semantics.
	if !op.BridgeSurfaceEvidence {
		l.LastCoordination = now
	}
	if op.Kind == OpSendMessage && op.Recovery != nil {
		if m := s.Messages[s.Serial+1]; m != nil && m.Recovery != nil {
			m.Recovery.Fence = s.recordedRecoveryFence(op.Recovery, m.From, m.Serial)
		}
	}
	if op.Kind == OpSendMessage && op.Merge != nil {
		if m := s.Messages[s.Serial+1]; m != nil && m.Merge != nil {
			m.Merge.Fence = s.MergeFence(m.Merge.From, m.Merge.Into, m.Serial)
		}
	}
	// ONE op, ONE serial.
	//
	// Several handlers allocate their own serial because they need it in the
	// result: an agent's key, a join's membership serial, an announcement's id.
	// Finishing again here allocated a SECOND for the same op, and the engine
	// appends at the final value, so the intermediate serial was never written:
	// a permanent hole in the ledger at a point where a real transition had
	// happened.
	//
	// This took a live board down. open_space advanced the serial by two on every
	// call, and one of the resulting holes held the op that re-created an agent,
	// so on restart the daemon replayed a board where that agent was still closed,
	// hit a sign_off it could not apply, and refused to start. The gap warning
	// at replay had been firing for weeks and reads as cosmetic; it was not.
	//
	// Detected by whether the handler already stamped its events rather than by a
	// flag: finish() writes the serial into every event it stamps, so a non-zero
	// serial on the first one IS the record that this op has been finished.
	if len(evs) == 0 || evs[0].Serial == 0 {
		s.finish(&evs, now)
	}
	if op.Kind == OpSendMessage && op.MailTrafficV1 {
		s.recordTrafficV1(l.ID, op.To, op.MsgType, now)
	}
	return res, evs, nil
}

func dedupKey(agent, id string) string { return agent + "\x00" + id }

// sendDigest binds a send's payload (recipient, type, body, deadline, and every
// attachment handle) so op_id dedup rejects a retry that reused the id with
// different content (SPEC §4).
// sendDigest binds EVERY field that changes what the message does.
//
// op_id makes a retry safe by returning the original result when the payload
// matches, and refusing with E_OP_ID_CONFLICT when it does not. That guarantee
// is only as good as the list below: a field left out is a field an agent can
// change while reusing an op_id, and the answer is `{"ok": true,
// "deduplicated": true}` over a message that still carries the old value.
//
// grant and adopt were missing, which made that a privilege bug rather than a
// nuisance: retry a plain request with `grant: "coordinator"` and the send
// reports success while the stored request grants nothing, or drop `grant` from
// a retry and the send reports success while approval still promotes somebody.
// choices was missing too, so an answer space could be silently stale.
//
// Found by an independent review before release. The rule: if it reaches the
// Message, it belongs here.

func (s *State) applyRegister(op *Op, now time.Time) (Result, []Event, error) {
	if len(op.Name) > s.Limits.MaxNameBytes || len(op.Description) > s.Limits.MaxDescBytes ||
		len(op.Nonce) > s.Limits.MaxIDBytes {
		return nil, nil, errTooLarge("name/description/nonce", s.Limits.MaxNameBytes)
	}
	kind := op.AgentKind
	if kind == "" {
		kind = KindEphemeral
	}
	if kind != KindEphemeral && kind != KindPersistent {
		return nil, nil, errf("E_BAD_KIND", "use ephemeral|persistent", "unknown agent kind %q", kind)
	}
	// Either the caller's own nonce or one minted for it. Old ops carry no
	// MintedNonce, so this refuses exactly what it always refused.
	if kind == KindPersistent && op.Nonce == "" && op.MintedNonce == "" {
		return nil, nil, errf("E_BAD_NONCE", "persistent agents require a client-generated nonce (≥128-bit random); it "+
			"doubles as the resume recovery credential: treat it as a secret", "nonce required for persistent agents")
	}
	// Response-loss retry: same nonce, agent still active, created within one
	// TTL → return the original result. Outside that window → reattach, or
	// E_NONCE_IN_USE if the nonce is being pointed at a different identity.
	if op.Nonce != "" {
		if id, ok := s.Nonces[op.Nonce]; ok {
			l := s.Agents[id]
			if l != nil && l.Status == StatusActive && now.Sub(l.LastCoordination) <= s.Limits.AgentTTL && l.CreatedSerial > 0 {
				res, evs := s.resumeLiveAgent(l, op, now)
				return res, evs, nil
			}
			// The nonce IS the recovery credential: for every kind of agent, not
			// just persistent ones.
			//
			// This used to refuse and say "use resume", which is the standing
			// -role path and does not apply to an ephemeral agent. So the advice
			// two hundred lines below. "register with a nonce to make recovery
			// require something only you hold": described a credential that could
			// not be used to recover anything. An agent that took the advice, kept
			// its nonce and came back after a restart was told its own nonce was
			// in use, by itself.
			//
			// The damage that caused is worth stating, because it is the whole
			// reason this is a recovery path and not a nicety: the reattach below
			// keys on (name, session_id), and the bridge derives session_id from
			// the harness's process id. That id cannot survive the harness
			// restarting, which is the exact event an agent needs to recover from.
			// Measured on a live fleet: four agents restarted, four re-registered
			// under their own names, and all four became siblings: builder-2,
			// api-a-2, api-b-2, orchestrator-2: with every message addressed to
			// them before the restart stranded in an agent nobody occupied. Nothing
			// looked broken. Every agent was green.
			//
			// A nonce has none of that fragility: the agent chooses it, keeps it,
			// and can present it after anything. It is also a real secret, unlike
			// the (name, session_id) pair, so this path is the SAFER of the two as
			// well as the durable one.
			//
			// Still refused when the name differs. A nonce recovers the identity it
			// was bound to; pointing it at a second name is not recovery, it is two
			// identities sharing one credential, and the honest answer is no.
			if l != nil && l.Name == op.Name {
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
				switch {
				case op.NoProcess:
					// Corrects a pid recorded earlier, which omitting one cannot.
					l.PID, l.ProcStart = 0, 0
				case op.V7Semantics:
					// THE SAME RULE AS THE LIVE RESUME. A recovery from a
					// different session or a different thread that stated no
					// pid kept the one the row had, which belonged to the
					// process that is gone: the next liveness sweep found it
					// dead and retired the agent that had just come back. The
					// first cut cleared it only when the session id moved and
					// left the new-thread case to the other path. Found by the
					// pre-release review, rounds forty-three and forty-six.
					l.takeActivation(op)
				case op.PID != 0:
					l.PID, l.ProcStart = op.PID, op.ProcStart
				}
				// Yield BEFORE taking what this op states: the ids it carries
				// were vetted by the ingress and are this row's to hold; the
				// ones it held from before its retirement are not.
				held := op.SessionID != "" && l.holdsSession(op.SessionID)
				if op.V7Semantics {
					s.yieldSessionsHeldElsewhere(l)
				}
				if op.SessionID != "" {
					l.SessionID = op.SessionID // the new session owns it now
				}
				// THE NONCE COMES BACK WITH THE AGENT.
				//
				// Archival blanks Agent.Nonce while keeping the nonce INDEX, so
				// this recovery path can still find the row. It never put the
				// nonce back, so a recovered agent had no durable identity:
				// AgentIdentity returned "", and a declared role could never
				// reconcile onto it again. An admin that went dormant for a
				// month came back as itself, with its mail and its claims, and
				// permanently without the role dibs.toml grants it.
				//
				// It is the same secret this branch just matched on, so putting
				// it back asserts nothing new.
				//
				// GATED ON THE RECORDED DECISION, never on the current code's
				// opinion. Without the gate this rewrote history: see
				// Op.RestoreNonce for what a v0.0.6 ledger replays to.
				if op.RestoreNonce && l.Nonce == "" && op.Nonce != "" {
					l.Nonce = op.Nonce
				}
				s.dropTakenSession(op, l)
				l.bindHarnessSessionAs(op.SessionAlias, op.SessionGuessed, op.V7Semantics)
				l.currentFrom(op, held)
				// LEDGERED, like every other transition.
				//
				// This branch rotates the token, wakes the agent, re-arms the
				// awareness gate and rebinds the session, and returned no events,
				// so finish() never ran, the serial never advanced, and the engine
				// (which appends only when the serial moves) never wrote it down.
				// Replay therefore never reattached: after a restart the agent was
				// stale again, the freshly issued token did not work, and the OLD
				// token came back to life. A rotated credential returning from the
				// dead is the worst shape this can take, and the documented
				// nonce-recovery path is exactly the case it broke.
				evs := []Event{{Type: "agent.reattached", Agent: l.ID, Data: map[string]any{
					"via": "nonce",
				}}}
				serial := s.finish(&evs, now)
				return Result{
					"agent_id": l.ID, "token": l.Token, "serial": serial,
					"reattached": true, "via": "nonce",
					"session_id": l.SessionID,
				}, evs, nil
			}
			return nil, nil, errf(
				"E_NONCE_IN_USE",
				"that nonce already belongs to agent "+id+", registered under a different name. "+
					"a nonce recovers one identity, so use the name it was bound to, or a new nonce",
				"nonce already bound to agent %s", id,
			)
		}
	}
	// Reattach: a woken agent has no token.
	//
	// A lifecycle hook can tell an agent it has mail, but a fresh turn carries no
	// token, so the agent would register again: getting a SIBLING agent that
	// cannot read or answer the mail addressed to the original. Measured live in
	// opencode: the model read its mail, then failed read_mail with E_NO_MESSAGE
	// because it was now a different agent.
	//
	// So a registration presenting both the same session_id AND the same name as a
	// live agent reattaches to it, rotating the token. This is what makes the
	// server's promise that "re-registering after context loss is always safe"
	// literally true.
	//
	// Trust boundary, stated precisely because it was overstated before.
	//
	// session_id is NOT a secret. The bridge derives it from the host's process
	// id (`host-<ppid>`), which any same-user process can enumerate with ps, and
	// the agent's name is on the board. So "name + session_id" is guessable, and
	// presenting both rotates the token: taking the mailbox, the actor
	// identity, and any role the agent holds. Verified against a running daemon:
	// a second registration with a victim's name and session id returned a
	// working token that read the victim's private mail.
	//
	// An agent that registered with a NONCE has a real secret, so that is what
	// reattaches it; session_id alone must not. An agent with only a session_id
	// keeps the old behaviour, because the alternative is that an agent which
	// genuinely lost its context can never recover, and the honest description
	// of that agent is "reclaimable by anyone who learns its session id", which
	// the result now says.
	//
	// What this does NOT fix: every agent shares one coordination secret, so
	// agent-to-agent isolation is a bar to raise, not a wall. See SECURITY.md.
	if res, evs := s.reattachBySessionID(op, now); res != nil {
		return res, evs, nil
	}

	live, persistent := 0, 0
	for _, l := range s.Agents {
		if l.Status == StatusActive || l.Sleeping() {
			live++
			if l.Kind == KindPersistent {
				persistent++
			}
		}
	}
	// Name WHICH ceiling, and its number.
	//
	// Both cases returned one static error reading "maximum number of agents
	// reached", which sent the reader to the wrong limit whenever it was the
	// persistent one: measured on a board holding 16 of 64 agents, where
	// registration was refused because all 16 were persistent and that cap is
	// 16. An operator reading "maximum number of agents" against a board that is
	// a quarter full has been told something true and useless.
	//
	// The remedy differs too, which is the better reason. A full board wants
	// finished agents signed off; a full PERSISTENT board usually means standing
	// identities accumulated as siblings, and the fix is to reclaim them rather
	// than to raise anything.
	if op.FullBoardPolicy == "" && live >= s.Limits.MaxAgents {
		return nil, nil, s.registrationLimitError(true)
	}
	if op.FullBoardPolicy == "" && kind == KindPersistent && persistent >= s.Limits.MaxPersistentAgents {
		return nil, nil, s.registrationLimitError(false)
	}
	id := agentID(s, op.Name)
	var evs []Event
	if op.Displaced != nil {
		evs = s.closeDisplacedAgent(op.Displaced, id, now)
	}
	// Lineage is claimed and proven separately. An unproven parent is displayed
	// and grants nothing; a vouched one inherits its parent's agents, skips an
	// exclusive queue, and is exempt from the parent's claims in the guard.
	parentProven := false
	if op.Parent != "" && op.ParentNonce != "" {
		if p := s.Agents[op.Parent]; p != nil && p.burnChildNonce(op.ParentNonce) {
			parentProven = true
		}
	}
	// The previous occupant of this thread loses it, from the field the ingress
	// check recorded. Read from the op rather than re-decided here, so replay
	// strips the same row without asking what "dormant" means today.
	s.dropTakenSession(op, nil) // the row is minted below; nothing to spare
	// THE MINTED NONCE IS USED HERE AND NOWHERE ELSE.
	//
	// Only a registration that CREATES an agent takes it. Every path above this
	// point reattaches or resumes an agent that already has a credential, and
	// the minted one is dropped: the daemon does not hand a returning agent a
	// new secret and it does not tell it about one.
	nonce, nonceMinted := op.Nonce, false
	if nonce == "" && op.MintedNonce != "" {
		nonce, nonceMinted = op.MintedNonce, true
	}
	l := &Agent{
		ID: id, Kind: kind, Name: op.Name, Description: op.Description, Agent: op.Agent,
		PID: op.PID, ProcStart: op.ProcStart, Status: StatusActive, SessionID: op.SessionID,
		Parent:           op.Parent,
		ParentProven:     parentProven,
		LastCoordination: now, Token: op.NewToken, Nonce: nonce,
		NonceMinted: nonceMinted,
		Slots:       map[string]Slot{},
	}
	// A NEW AGENT DOES NOT INHERIT THE LAST ONE'S MAIL.
	//
	// An id is derived from the name, so a name that comes back reuses the id,
	// and mail outlives the row it was addressed to: a sweep written before
	// v0.0.7 deletes the row and keeps the messages, deliberately and
	// unchangeably, because its op does not carry the decision. Those messages
	// are expired with a reason the SENDER reads, which is why they are kept and
	// must not be deleted. But they are still addressed to this id, so the next
	// agent to take the name saw them in its inbox, bodies and all. Measured:
	// registering the same name after such a sweep showed the previous
	// occupant's question verbatim.
	//
	// The watermark is the mechanism that already exists for exactly this,
	// "mail with serial below it is not mine", and the retention sweep uses it.
	// Raising it here loses the new agent nothing: every message below it was
	// addressed to somebody else.
	//
	// The messages are untouched, which is what keeps the sender's record and
	// any later ack of one working: an ack resolves by serial and does not
	// consult this.
	if op.V7Semantics {
		for _, m := range s.MailTo(id) {
			if m.To == id && m.Serial >= l.TruncatedBefore {
				l.TruncatedBefore = m.Serial + 1
			}
		}
		// NOR ITS ATTACHMENTS. A sweep written before v0.0.7 purged the row
		// and kept its blob ownership, deliberately and unchangeably, so the
		// next agent to take the name held every blob the previous occupant
		// had put, and ownership is an authorisation on its own. A fresh row
		// has put nothing: any ownership under this id is a predecessor's,
		// and no later sweep can repair it because the row it belonged to is
		// already gone. Found by the pre-release review, round forty.
		for _, b := range s.Blobs {
			delete(b.Owners, id)
		}
	}
	s.Agents[id] = l
	l.RegisteredFrom = op.RegisteredFrom
	l.bindHarnessSessionAs(op.SessionAlias, op.SessionGuessed, op.V7Semantics) // the name its hooks use, if different
	l.currentFrom(op, false)                                                   // a fresh row held nothing
	if nonce != "" {
		s.Nonces[nonce] = id
	}
	evs = append(evs, Event{Type: "agent.registered", Agent: id, Data: map[string]any{
		"name": op.Name, "kind": kind, "description": op.Description,
	}})
	serial := s.finish(&evs, now)
	l.CreatedSerial = serial
	res := Result{
		"agent_id": id, "token": op.NewToken, "serial": serial,
		"gate": "call check_in to acknowledge the board before declare or claim",
	}
	// A MINTED NONCE IS HANDED BACK, or it protects nothing.
	//
	// The nonce is the only credential that outlives the process, so an agent
	// that is never told the one made for it is an agent nobody can ever become
	// again: a durable mailbox with no way back into it, which is exactly the
	// orphan `adopt_agent` exists to clean up after. Returned here, on the one
	// path that actually minted one, so a reattach or a resume cannot echo a
	// secret the caller already holds.
	if nonceMinted {
		res["nonce"] = nonce
	}
	// Hand back the session_id the agent was actually filed under.
	//
	// Reattach keys on (name, session_id), and both halves have to be presentable
	// by the agent for that to be a recovery path rather than a description of
	// one. The name it chose; the session_id it usually did NOT: the bridge
	// supplies it when the model leaves the argument empty, which is almost
	// always. So the agent was told "re-register with the same name and
	// session_id" while holding only one of the two, and there was no call
	// anywhere in the protocol that would tell it the other.
	//
	// Reported from inside the failure by an agent that had just been forked into
	// a sibling: "nothing exposes my session_id to me. If that is an AND, an agent
	// that cannot learn its session_id can never reattach, and the documented
	// recovery path is unreachable in exactly the case it exists for."
	if op.SessionID != "" {
		res["session_id"] = op.SessionID
	}
	// The name was taken, so this agent is addressed as something else.
	//
	// Said out loud because the agent asked for one name, received another, and
	// nothing told it why. A reviewer asked to register as `sol` and was handed
	// `sol-4` across three runs, noticing only because it happened to read the
	// id, and an agent that does not notice publishes the wrong address, tells
	// colleagues to write to `sol`, and never learns why the mail stops.
	//
	// The holder is named along with its state, because that decides what to do
	// about it. A stale or dormant agent still owns its mailbox: taking its name
	// would silently redirect mail meant for somebody else, which is the failure
	// this suffix exists to prevent. So the answer is not to seize the name but
	// to say who has it, and how to become them if they are in fact you.
	if want := slug(op.Name); want != "" && id != want {
		note := "you asked for " + op.Name + " and your id is " + id + ": " + want +
			" is already taken"
		if holder, ok := s.Agents[want]; ok {
			article := " by a "
			if st := string(holder.Status); st != "" && strings.ContainsRune("aeiou", rune(st[0])) {
				article = " by an "
			}
			note += article + string(holder.Status) + " agent"
			if holder.StaleReason != "" {
				note += " (" + holder.StaleReason + ")"
			}
			// Two different reasons, and saying the wrong one is worse than saying
			// nothing. A stale or dormant agent can still be written to, so handing
			// its name away would redirect somebody else's mail. A retired one
			// cannot receive anything (applySend refuses closed and archived) so
			// it is holding the name purely because its id is stamped into every
			// ledger record that ever named it, and reusing the id would make that
			// history ambiguous. The first is a live conflict; the second is an
			// audit constraint, and an agent reading this can tell which it hit.
			switch holder.Status {
			case StatusClosed, StatusArchived:
				note += ", which is retired and can no longer receive mail: it holds the " +
					"id only because the ledger's history refers to it, and reusing the id " +
					"would make those records mean two different agents"
			default:
				note += ", which still holds its mailbox: a new agent cannot take the name " +
					"without redirecting mail meant for it"
			}
		}
		note += s.shadowedNameNote(want, op.Name) // see address.go
		note += ". Others will address you as " + id + ". If that older agent is YOU, " +
			"reattach instead: register again with its nonce (name may be omitted), " +
			"or the same name and session_id, and you get the agent and its mail back " +
			"rather than another sibling"
		res["name_note"] = note
	}
	// An id that owes nothing to the name asked for is a surprise, and the agent
	// is the only party that can correct it.
	if op.Name != "" && slug(op.Name) == "" {
		res["name_note"] = "your current name is " + op.Name + "; your stable id is " + id +
			" because ids must be ASCII. Others can address you by either."
	}
	// A name that says nothing. Not an error: a name is advisory, and refusing
	// one would be coercion over a label.
	//
	// It is worth saying anyway, because the cost lands on somebody who is not
	// here. An agent picks its name in its first seconds, before it knows what
	// it will be doing, so "agent", "claude-1" and "worker" are exactly what a
	// cold start produces; then a human opens a board of nine agents and every
	// row is a synonym for "an agent". The register result is the one moment
	// this can be said to the party that can fix it, and `update` is now the fix,
	// so say both.
	if generic := genericAgentName(op.Name); generic != "" {
		res["naming"] = "\"" + op.Name + "\" may not distinguish you from other agents: " +
			"a human scanning the board needs to know which row to address. Your id is fixed at " +
			id + ", but your current name is not: call update(name=…) when you have a clearer address."
	}
	// An agent whose only recovery credential is a session id is reclaimable by
	// anyone who learns that id, and the bridge derives it from a process id
	// that any same-user program can enumerate. Say so, rather than letting the
	// word "credential" imply a secret.
	// The EFFECTIVE nonce: a persistent agent that sent none was given one
	// above and returned it, and telling it in the same reply that it cannot
	// be reclaimed and should re-register with a fresh nonce is how the
	// sibling mailbox this release exists to prevent gets made. Found by the
	// pre-release review, round nine.
	if nonce == "" && op.SessionID != "" {
		res["recovery"] = "this agent can be reclaimed by presenting its name and the session_id above, " +
			"neither of which is secret. AND that session_id will not survive your harness " +
			"restarting, because it names the harness process. To be able to recover after a " +
			"restart, re-register now with a nonce (a random id >=128-bit that you keep): same " +
			"name + same nonce reattaches you to this agent and its mail, after anything."
	}
	// A MINTED NONCE DOES NOT CLOSE THE GUESSABLE PATH, and the reply said
	// nothing: the warning above required an empty nonce, every persistent
	// registration now has one, so an agent that let Dibs mint it was told
	// nothing about being reclaimable by name and session id, which it is,
	// deliberately (see reattachBySessionID). Said here, without advice to
	// re-register, which is how a sibling mailbox gets made. Found by the
	// pre-release review, round forty-eight.
	if nonceMinted && op.SessionID != "" {
		res["recovery"] = "the nonce above was minted for you and reattaches you after a restart. " +
			"Because you did not choose it, this agent can ALSO be reclaimed by presenting its " +
			"name and the session_id above, neither of which is secret. An agent registered " +
			"with a nonce it chose is reclaimable only by that nonce; keep this one, and choose " +
			"your own next time for anything you care about."
	}
	if nonce == "" && op.SessionID == "" {
		// With neither recovery credential this agent cannot be reclaimed: lose the
		// token and every message addressed to it becomes unreachable: the agent
		// re-registers, gets a sibling, and cannot answer the mail that woke it.
		// Say so now, while it is still free to fix, rather than at the moment an
		// agent discovers it has been woken into a dead end.
		res["recovery"] = "no session_id or nonce given, so this agent cannot be reclaimed if you " +
			"lose your token: re-registering would create a SECOND agent and this one's mail would " +
			"be unreachable. Re-register with a nonce (a random id >=128-bit that you keep): same " +
			"name + same nonce reattaches you to this agent and its mail, and is the only credential " +
			"that survives your harness restarting."
	}
	// The name was taken, so this agent is a SIBLING of an agent that is already
	// on the board, and mail addressed to that name will never arrive here.
	//
	// This is the one failure the recovery hint above does not cover. Once the
	// bridge started supplying a per-process session_id, that hint stopped firing
	// entirely, yet the trap remained: a one-shot run registers "beta", asks a
	// question, exits; the next run is a NEW process with a NEW session_id, so it
	// registers "beta" again, becomes "beta-2", and finds an empty inbox. Measured
	// end to end with two real opencode agents: the answer was delivered
	// correctly to "beta" and the asker never saw it.
	//
	// Nothing here is wrong at the protocol level: a new session genuinely is a
	// new agent. What was wrong is that it happened in silence. Say it at the
	// moment it happens, and say what mail is being left behind.
	if sib := s.siblingByName(op.Name, id); sib != nil {
		msg := "an agent named " + op.Name + " already exists as " + sib.ID +
			": you are " + id + ", a separate agent. Mail addressed to " + sib.ID +
			" will NOT appear in your inbox."
		if n := len(s.Inbox(sib.ID)); n > 0 {
			msg += " It is holding " + itoa(n) + " message(s) you cannot read."
		}
		// The corrective call has to be one that EXISTS.
		//
		// This said "ask a coordinator to merge_spaces <new> into <old>", which
		// is lane-era residue: merge_spaces takes SPACE ids and these are AGENT
		// ids, so following it fails with E_NO_SPACE. It was printed at the one
		// moment mail becomes unreachable, which is the worst place in the
		// product for a hint to be wrong, and it was found by following it.
		// And the LAST line has to be one this agent can act on by itself.
		//
		// It ended on adopt_agent, which needs the human at the machine or a
		// coordinator: an authority the agent reading it does not have and cannot
		// get from where it is standing. So the honest reading was "you have lost
		// your mail", and the reachable action was to carry on as a sibling.
		// Every duplicate on a real board arrived this way: dibs-maintainer, -2
		// and -3; codex-root and -2; codex-1 and -2.
		//
		// Asking IS an action it can take, and approving it performs the move.
		res["name_taken"] = msg + " If you ARE that agent returning, you can still get back in:" +
			" register again with the nonce you kept, and you reattach to it" +
			" instead of forking. If you kept no nonce and no session_id, nobody can become it" +
			" again, so ASK for its mail instead: send(to: \"coordinator\", type: \"request\"," +
			" adopt: \"" + sib.ID + "\", body: why it is yours). Their Approve moves that" +
			" mailbox onto you. Address the human's row instead if nobody holds the" +
			" coordinator role. Do not carry on as a sibling: that is how a board fills up" +
			" with -2 and -3."
	}
	return res, evs, nil
}

// genericAgentName reports the placeholder a name reduces to, or "".
//
// The test is deliberately narrow: the whole name, minus a trailing counter,
// must BE a placeholder. "reviewer-2" and "claude-code-linter" are specific
// enough to pick out of a roster and are left alone; "claude-2" and "agent" are
// not. Naming yourself after the model or the harness is the same failure in a
// different coat, because both are already shown next to the name.
func genericAgentName(name string) string {
	base := strings.ToLower(strings.TrimSpace(name))
	base = strings.TrimRight(base, "0123456789")
	base = strings.TrimRight(base, "-_ .")
	switch base {
	case "agent", "assistant", "ai", "bot", "model", "llm",
		"worker", "helper", "runner", "task", "job", "session", "instance",
		"main", "default", "temp", "tmp", "test", "dev", "me", "user", "new",
		"claude", "claude-code", "codex", "gpt", "opus", "sonnet", "haiku",
		"gemini", "cursor", "copilot", "opencode", "pi", "hermes", "anthropic":
		return base
	}
	return ""
}

// applyUpdate revises what an agent SAYS ABOUT ITSELF: its display name, its
// description, and the self-reported half of its identity.
//
// The ID is not among them, deliberately. An id is an ADDRESS: mail, claims,
// space membership and every hint that names an agent are keyed on it, and a
// mutable address is a message delivered to the wrong agent, or to nobody. So a
// rename here changes the label a human reads and nothing about where things
// arrive, and the result says so in the same breath rather than leaving the
// caller to discover it the hard way.
//
// Why this exists at all: an agent picks its name in its first seconds, before
// it knows what it is going to be doing, and "agent" or "claude-1" is what that
// produces. The board then carries that name for the agent's whole life. Making
// the descriptive half mutable is the difference between a roster a human can
// read and a list of placeholders.
//
// Note the asymmetry in what an empty value means. Description clears, because
// that is what it has always done and ledgers already hold `update` ops with an
// empty description whose recorded effect was to clear it: making empty mean
// "leave alone" would silently re-fold that history into a different state.
// Name and the identity fields are new here, so no ledger has them set, and
// merge-when-non-empty is free of that constraint AND is the useful semantic:
// an agent updating its branch must not have to restate its model.
// mergeIdentity overlays the self-reported identity fields an agent may revise,
// and returns the ones it actually changed.
//
// Only the self-reported half is settable. Harness and Version come from the
// MCP handshake: the CLIENT states those, which is the one part of an identity
// that is not the model's word for itself, and letting the model overwrite them
// would throw away the only trustworthy field on the board. Project, RepoDir,
// RepoRemote, RepoRoots and RepoRoot are resolved from the filesystem by the
// server and compared by the fold; an agent asserting them could make its work
// look like it lives in a repository it has never touched, and RepoRoot is the
// sharpest of the five for that, because it is the prefix a claim's portable
// name is measured from: an agent choosing its own root chooses what its claims
// collide with.
func (a *Agent) mergeIdentity(in *AgentInfo) []string {
	if a.Agent == nil {
		a.Agent = &AgentInfo{}
	}
	var changed []string
	for _, f := range []struct {
		name string
		dst  *string
		src  string
	}{
		{"model", &a.Agent.Model, in.Model},
		{"provider", &a.Agent.Provider, in.Provider},
		{"effort", &a.Agent.Effort, in.Effort},
		{"surface", &a.Agent.Surface, in.Surface},
		{"title", &a.Agent.Title, in.Title},
		{"branch", &a.Agent.Branch, in.Branch},
	} {
		if f.src != "" && f.src != *f.dst {
			*f.dst = f.src
			changed = append(changed, f.name)
		}
	}
	if in.Surface != "" && (a.Agent.HostedBy != in.HostedBy || a.Agent.HostedByCreated != in.HostedByCreated) {
		a.Agent.HostedBy, a.Agent.HostedByCreated = in.HostedBy, in.HostedByCreated
		changed = append(changed, "hosted_by")
	}
	// The location group, together, and only when a cwd came with it.
	//
	// Together because they are one fact: project and the repo fields are
	// DERIVED from the cwd by the server at ingress, so applying the cwd and
	// leaving them would leave an agent whose recorded repository describes
	// where it used to be. Only-when-cwd because that derivation is what keeps
	// the rule above true: an agent asserts where it is working, and the server
	// says what repository that is. Nothing reads these off the wire.
	//
	// AND WHEN ONLY THE DERIVED HALF MOVED. This applied the group when the
	// cwd differed and nothing else: an agent that registered in a directory
	// before `git init`, or whose repository changed its remote, corrected
	// with the same cwd, the ingress resolved the new repository, and the
	// fold discarded it and reported success with the old identity. The
	// group applies when any of its fields differ. Found by the pre-release
	// review, round thirty-five.
	// The machine, when the server stated one. Derived like the location group
	// and never off the wire: resolveHostID stamps it from the connection, so an
	// update from a loopback caller carries this daemon's own id and one from a
	// remote caller carries what its transport vouched for. Only when stated,
	// because every update on disk before the field existed carries none, and
	// blanking on absence would strip a row's machine on every self-reported
	// title change.
	if in.HostID != "" && in.HostID != a.Agent.HostID {
		a.Agent.HostID = in.HostID
		a.AntigravityBindingSerial = 0
		changed = append(changed, "host")
	}
	if in.CWD != "" {
		moved := in.CWD != a.Agent.CWD
		rederived := in.Project != a.Agent.Project || in.RepoDir != a.Agent.RepoDir ||
			in.RepoRemote != a.Agent.RepoRemote || in.RepoRoots != a.Agent.RepoRoots ||
			in.RepoRoot != a.Agent.RepoRoot
		if moved || rederived {
			a.Agent.CWD = in.CWD
			a.Agent.Project, a.Agent.RepoDir = in.Project, in.RepoDir
			a.Agent.RepoRemote, a.Agent.RepoRoots = in.RepoRemote, in.RepoRoots
			a.Agent.RepoRoot = in.RepoRoot
			if moved {
				changed = append(changed, "cwd")
			} else {
				changed = append(changed, "repo")
			}
		}
	}
	return changed
}

// applyWake is the ledgered dormant/stale → active transition (SPEC §2).
//
//nolint:unparam // the (Result, []Event, error) shape is the dispatch contract
func (s *State) applyWake(l *Agent) (Result, []Event, error) {
	if !l.Sleeping() {
		return Result{"ok": true}, nil, nil // no-op: unchanged, not ledgered
	}
	ev := "agent.recovered"
	if l.Status == StatusDormant {
		ev = "agent.awoke"
	}
	l.Status, l.StaleReason = StatusActive, ""
	l.StaleSince, l.DormantSince = time.Time{}, time.Time{}

	// DOES NOT RE-ARM THE AWARENESS GATE, and it used to.
	//
	// A wake is the same session calling again with the same token: nothing
	// about the agent's awareness changed, only the board's label for it. It
	// re-armed the gate anyway, and together with the sweep re-arming it on the
	// way down, that locked live agents out: a process restart the board misread
	// as a crash got the agent swept, woken by its next call, swept again, with
	// its acknowledgement erased twice per cycle, so declare was refused forever
	// under a hint to call check_in, which it had just done. The architect and
	// k7-dev hit it on the same day.
	//
	// The gate re-arms when the CREDENTIAL rotates, which is exactly when a new
	// session takes the identity: register, reattach and resume each mint a
	// token and each re-arm. A wake mints none, deliberately (rotating here would
	// revoke the caller's credential mid-call), and that same fact is why it no
	// longer re-arms. "Activation" reads as one thing and is two; the gate now
	// follows the one that means new awareness. the maintainer's rule behind it: an agent
	// that is not archived is live, so a liveness flip must not cost it anything.
	return Result{"ok": true}, []Event{{Type: ev, Agent: l.ID}}, nil
}

// applyAckBoard is the atomic checkpoint (SPEC §10): awareness ack + delivery
// transitions of returned pending mail, one op, one serial; snapshot is the
// post-state.
func (s *State) applyAckBoard(l *Agent, op *Op, now time.Time) (Result, []Event) {
	evs := []Event{{Type: "board.acked", Agent: l.ID}}
	// check_in is how an agent ALREADY on the board gets the name its hooks
	// use: it is the one call they all keep making. See bindHarnessSession.
	s.dropTakenSession(op, l)
	bound := l.bindHarnessSessionAs(op.SessionAlias, op.SessionGuessed, op.V7Semantics)
	if op.ProcessRefresh {
		l.PID, l.ProcStart = op.PID, op.ProcStart
	}
	selected := map[uint64]bool{}
	if op.MailboxSerials != nil {
		for _, serial := range *op.MailboxSerials {
			selected[serial] = true
		}
	}
	for _, m := range s.Inbox(l.ID) {
		if op.MailboxSerials != nil && !selected[m.Serial] {
			continue
		}
		if m.State == MsgStatePending {
			m.State = MsgStateDelivered
			m.DeliveredAt = s.Serial + 1
			if m.ResponseWindowSec > 0 {
				m.DeliveredTime = now
				startResponseClock(m, now)
			}
			evs = append(evs, Event{
				Type: "message.delivered", Agent: l.ID, To: m.From,
				Data: map[string]any{"msg_serial": m.Serial},
			})
		}
	}
	// One walk, and reused below: Inbox scans every message on the board and
	// sorts, and this result asked for it twice under two names.
	inbox := s.Inbox(l.ID)
	l.AckedSerial = s.Serial + 1
	res := Result{
		"ok": true, "acked_serial": s.Serial + 1, "serial": s.Serial + 1,
		// Both names for the same mail: the inbox tool calls this `messages` and
		// this call named it `inbox`, each using the other's name, so an agent
		// reading the obvious key from either one got an empty list. See
		// Engine.Inbox.
		// The live writer projects the board from the completed state.
		"inbox": inbox, "messages": inbox,
		"truncated_before_serial": l.TruncatedBefore,
		"announcements":           s.UnackedFor(l.ID),
		// Empty unless this call bound one: a binding nothing reports is a
		// binding nobody can check.
		"session_id": bound,
	}
	// Absent unless it applies, which is nearly always. See UnanswerableSenders.
	if gone := s.UnanswerableSenders(inbox); len(gone) > 0 {
		res["unanswerable_senders"] = gone
	}
	return res, evs
}

func (s *State) applyClose(l *Agent, now time.Time) (Result, []Event) {
	l.Status = StatusClosed
	l.Token = ""
	released := s.releaseClaims(l.ID)
	evs := []Event{{Type: "agent.closed", Agent: l.ID}}
	evs = append(evs, s.departAllChannels(l.ID)...)
	for _, p := range released {
		evs = append(evs, Event{Type: "claim.released", Agent: l.ID, Data: map[string]any{"path": p}})
	}
	evs = append(evs, s.strandedQuestions(l, now)...)
	res := Result{"ok": true, "released_claims": len(released)}
	if l.Kind == KindPersistent {
		res["note"] = "Your persistent identity is closed and unreachable. It cannot reopen. " +
			"To return, register with a new nonce to create a new identity; the old mailbox does not move. " +
			"When only a task is finished, undeclare its slot and keep the agent reachable."
	}
	return res, evs
}

// strandedQuestions terminates the questions a departing agent will never answer.
//
// The sweep already decides this correctly, and has a branch and a sentence
// written for exactly this case. "recipient closed its agent before answering
// … nobody will answer this now". It just does not run until the DEADLINE. So
// an agent that asked a question with a ten-minute deadline waited the whole
// ten minutes for an answer that became impossible in the first second, while
// the board knew: a closed agent cannot resume (resume returns
// E_AGENT_CLOSED) and Gone() is documented as "never comes back".
//
// Ten minutes of an agent blocking on a certainty is the cost, and it is paid
// by the one participant who did nothing wrong.
func (s *State) strandedQuestions(gone *Agent, now time.Time) []Event {
	var evs []Event
	// Sorted: these events go into the ledger in this order.
	for _, serial := range sortedKeys(s.Messages) {
		m := s.Messages[serial]
		if m.To != gone.ID || m.Terminal() || !m.Expecting() {
			continue
		}
		m.State = MsgStateExpiredDead
		m.ExpireDetail = "recipient closed its agent before answering; it finished deliberately " +
			"and released its claims, so this is not a crash and there is nothing of its to " +
			"verify: nobody will answer this now"
		m.TerminalAt = now
		evs = append(evs, Event{
			Type: "message." + m.State, Agent: m.To, To: m.From,
			Data: map[string]any{"msg_serial": m.Serial, "detail": m.ExpireDetail},
		})
	}
	return evs
}

func (s *State) applySetSlot(l *Agent, op *Op) (Result, []Event, error) {
	if l.AckedSerial == 0 {
		return nil, nil, ErrMustAck
	}
	if len(op.Text) > s.Limits.MaxBodyBytes || len(op.Dirs) > s.Limits.MaxDirs {
		return nil, nil, errTooLarge("slot text/dirs", s.Limits.MaxBodyBytes)
	}
	id := op.SlotID
	if id == "" {
		// The next FREE id, not len+1. Counting produced a collision the moment
		// a middle slot was cleared: with s1,s2,s3 and s2 gone, len is 2 and the
		// next id is "s3", which already exists, so the new declaration
		// silently overwrote the old one and the limit check waved it through
		// because the id was not new. For an agent that has never cleared a slot
		// this generates exactly the ids it always did.
		for n := len(l.Slots) + 1; ; n++ {
			id = "s" + itoa(n)
			if _, taken := l.Slots[id]; !taken {
				break
			}
		}
	}
	if _, exists := l.Slots[id]; !exists && len(l.Slots) >= s.Limits.MaxSlotsPerAgent {
		return nil, nil, errf("E_SLOT_LIMIT", "undeclare an old slot first", "agent has %d slots (max)", len(l.Slots))
	}
	if len(op.Refs) > s.Limits.MaxDirs {
		return nil, nil, errTooLarge("refs", s.Limits.MaxDirs)
	}
	// Declaration-time overlap detection (the duplicate-objective fix). Purely advisory: the
	// slot is always set (we never block someone from declaring work) but
	// BOTH sides learn immediately that two agents intend the same scope, which
	// is the earliest honest moment to catch duplicated effort.
	overlaps := s.overlapsForSlot(Slot{Refs: op.Refs, Dirs: op.Dirs, Waiting: op.Waiting}, l.ID)
	complementary := 0
	for i := range overlaps {
		o := &overlaps[i]
		o.Complementary = o.Complementary || Complementary(op.Activity, o.Activity)
		if (o.Signal == SignalSameObjective || o.Signal == SignalCoordination) && o.Complementary {
			complementary++
		}
	}
	sortOverlaps(overlaps)
	l.Slots[id] = Slot{
		ID: id, Text: op.Text, Dirs: op.Dirs, Refs: op.Refs,
		Activity: op.Activity, Holds: op.Holds,
		Waiting: op.Waiting, RecheckSec: op.RecheckSec,
		// Recorded, never recomputed: replay must reconstruct the same footprint
		// rather than re-scoring against a reindexed repository.
		Predicted:     op.Predicted,
		Index:         op.Index,
		IndexSupplied: op.IndexSupplied,
		Footprints:    op.Footprints,
		UpdatedSerial: s.Serial + 1,
	}

	evs := []Event{{Type: "slot.set", Agent: l.ID, Data: map[string]any{
		"slot_id": id, "text": op.Text, "dirs": op.Dirs, "refs": op.Refs,
		"overlaps": len(overlaps),
	}}}
	// An agent updating its focus naturally calls declare again with new text
	// and no slot_id, which MINTS A SLOT every time, so an agent that is simply
	// working stacks declarations until it hits the cap and starts erroring. The
	// tool cannot know whether a second slot was intended, so it does not
	// guess: it says what it did and what to pass to update instead. Told, not
	// prevented.
	grew := op.SlotID == "" && len(l.Slots) > 1
	// Tell the incumbents too: an overlap only one side can see is how the
	// measured collision survived for days.
	notified := map[string]bool{}
	strong, unconfirmed := 0, 0
	for _, o := range overlaps {
		if o.Signal == SignalUnconfirmedRef {
			unconfirmed++
		}
		if o.Strong() {
			strong++
		}
		if notified[o.Agent] {
			continue
		}
		notified[o.Agent] = true
		evs = append(evs, Event{
			Type: "slot.overlap_noted", Agent: l.ID, To: o.Agent,
			Data: map[string]any{"slot_id": id, "text": op.Text, "signal": o.Signal},
		})
	}
	res := Result{"ok": true, "slot_id": id}
	if grew {
		res["note"] = "this ADDED a slot (" + id + "); your agent now declares " +
			itoa(len(l.Slots)) + ". If you meant to change what you are doing rather than " +
			"take on something additional, pass slot_id=\"" + id + "\" next time, or undeclare the " +
			"ones you have finished: an agent declaring five things is read as doing five things."
	}
	if len(overlaps) > 0 {
		res["overlaps"] = overlaps
	}
	switch {
	case strong > 0:
		res["warning"] = "another agent is already pursuing the same objective: you are probably " +
			"about to duplicate its work. Read its slot, then message it (question/handoff) to " +
			"split or stand down. This is the measured failure; do not just proceed."
	case complementary > 0:
		res["note"] = "shared coordination or complementary roles on the same work item: " +
			"coordinate here rather than duplicate each other. Read the peer's slot and " +
			"exchange status, the artifact or verdict."
	case unconfirmed > 0:
		res["note"] = unconfirmedRepositoryHint
	case len(overlaps) > 0:
		res["note"] = "other agents are active on these paths. Concurrent edits are normal: this is " +
			"awareness, not a conflict. Coordinate only if your changes are semantically incompatible."
	}
	if unconfirmed > 0 && strong == 0 {
		if note, _ := res["note"].(string); note != "" && note != unconfirmedRepositoryHint {
			res["note"] = note + "; " + unconfirmedRepositoryHint
		}
	}
	return res, evs, nil
}

func (s *State) applyClearSlot(l *Agent, op *Op) (Result, []Event, error) {
	if _, ok := l.InheritedDeclarations[op.SlotID]; ok {
		delete(l.InheritedDeclarations, op.SlotID)
		return Result{"ok": true, "retired_inherited": true},
			[]Event{{Type: "slot.inherited_retired", Agent: l.ID, Data: map[string]any{"slot_id": op.SlotID}}}, nil
	}
	if _, ok := l.Slots[op.SlotID]; !ok {
		return nil, nil, errf("E_NO_SLOT", "list your slots via the board", "no slot %q", op.SlotID)
	}
	delete(l.Slots, op.SlotID)
	return Result{"ok": true},
		[]Event{{Type: "slot.cleared", Agent: l.ID, Data: map[string]any{"slot_id": op.SlotID}}}, nil
}

// Answerable reports whether mail addressed to this id can be delivered.
//
// ONE predicate, because there are two callers and they disagreed by omission.
// applySend refused a send to a closed or archived agent; the inbox said
// nothing about receiving mail FROM one, so the only way to find out was to try
// and be refused. Two places asking "can this agent receive mail" is two places
// to answer it differently, which is how the inbox came to be silent about the
// one fact a reader needs.
//
// RETIRED, NOT Gone(), and archiving is the difference.
//
// Gone() answers "is this identity finished with, so stop carrying it in queues
// and memberships", and archived belongs there. Whether mail can be DELIVERED
// is a different question, and archived does not belong in that one. The row
// survives archiving for ArchiveRetention, seven days, for the express purpose
// of letting the agent come back with its nonce, mailbox intact. For those
// seven days this predicate held an identity the board could restore and
// refused to let anyone write to it: the mailbox was preserved and sealed.
//
// On the shipped defaults an EPHEMERAL agent reaches archived AgentTTL +
// StaleGrace after its last call, five minutes plus thirty, so this was not a
// rare terminal state. It was where an agent went for working quietly.
//
// Purged is still unanswerable: the row is nil, Retired() reports nil as
// retired, and the id has been released for reuse, which is exactly what
// IsRetiredSender exists to keep straight.
func (s *State) Answerable(id string) bool {
	return id != "" && !s.Agents[id].Retired()
}

// UnanswerableSenders names the senders of this mail that can no longer be
// replied to, with the SAME hint the send path would have given.
//
// Computed at read time and never stored: liveness is a fact about now, and
// core.Message is a ledgered struct whose json tags are frozen, so a
// `from_status` field on it would freeze a wire name for something that is
// stale the moment it is written.
//
// Empty, and therefore absent from the result, on the overwhelmingly common
// path where every sender is still there. This matters most for adopted mail:
// inherited mail is old by definition, so its senders are the likeliest rows on
// the board to have evaporated, and the feature that recovers stranded mail is
// the one that most reliably hands you mail you cannot answer. Reported from a
// live board, where the only correct reply was telling the sender the desk had
// changed hands, and that was the one reply the board could not deliver.
func (s *State) UnanswerableSenders(mail []*Message) []Result {
	seen := map[string]bool{}
	var out []Result
	for _, m := range mail {
		if m.From == "" || seen[m.From] || s.Answerable(m.From) {
			continue
		}
		seen[m.From] = true
		out = append(out, Result{
			"from": m.From,
			"hint": nearestAgentsHint(s, m.From),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["from"].(string) < out[j]["from"].(string)
	})
	return out
}

// quoteOrNone renders a session id for a result, or says there was none.
func quoteOrNone(s string) string {
	if s == "" {
		return "no primary session id"
	}
	return strconv.Quote(s)
}

// operatorFallback names the human's own agent, because it is the one address
// that is always there.
//
// An agent that finishes work and wants to report it can find the recipient
// gone: agents are reaped, and the agent that asked for the work may be the one
// that ended. A reviewer hit exactly this: its report was addressed to an agent
// that had been reaped, the refusal listed live agents, and it concluded there was
// no durable delivery path at all. It then tried broadcast, which is
// coordinator-only and correctly refused, and the review survived only in its own
// stdout.
//
// There WAS a path and nothing pointed at it. The operator's agent is persistent,
// exists as soon as anyone opens the board, and belongs to the one participant
// who always wants to know. It was already in that list of live agents, spelled
// like any other agent, with nothing to say it was the person.
//
// Named only when it is not the agent being looked for, and only when it exists,
// on a board no human has opened there is nothing to offer, and inventing one
// would be worse than the silence.
func operatorFallback(s *State) string {
	for id, l := range s.Agents {
		if l.Agent == nil || l.Agent.Surface != "web" {
			continue
		}
		if l.Status == StatusClosed || l.Status == StatusArchived {
			continue
		}
		return ". If this was a report for a person rather than an agent, the operator " +
			"is on this board as " + id + ": that agent is persistent and outlives the " +
			"agents, so it is the address that keeps working when the one you wanted is gone"
	}
	return ""
}

func (s *State) applySend(l *Agent, op *Op, now time.Time) (Result, []Event, error) {
	to := s.Agents[op.To]
	if !s.Answerable(op.To) {
		// Name the candidates. "Check the board" is advice the agent has to act
		// on with another call, and it already told us who it meant: an agent
		// that addressed "claude" and was told to go looking gave up instead,
		// rather than guessing which of the live agents was the right one.
		return nil, nil, errf("E_NO_AGENT", nearestAgentsHint(s, op.To), "no live agent %q", op.To)
	}
	switch op.MsgType {
	case MsgNotify, MsgQuestion, MsgRequest, MsgHandoff:
	default:
		return nil, nil, errf("E_BAD_TYPE", "use notify|question|request|handoff", "unknown message type %q", op.MsgType)
	}
	if len(op.Body) > s.Limits.MaxBodyBytes || len(op.OpID) > s.Limits.MaxIDBytes {
		return nil, nil, errTooLarge("body/op_id", s.Limits.MaxBodyBytes)
	}
	atts, err := s.validateAttachments(l, op.Attachments)
	if err != nil {
		return nil, nil, err
	}
	op.Attachments = atts
	// Identified-op dedup (SPEC §4): digest-bound, effectively-once within
	// the lesser of the window and the per-agent cap.
	digest := sendDigest(op)
	if op.OpID != "" {
		if rec, exists := s.Dedup[dedupKey(l.ID, op.OpID)]; exists {
			if rec.Digest != digest {
				return nil, nil, errf("E_OP_ID_CONFLICT", "op_id was already used with a different payload; generate a "+
					"fresh op_id", "op_id reuse with different request")
			}
			result := Result{"ok": true, "msg_serial": rec.Serial, "deduplicated": true}
			addSupersededResult(result, op)
			return result, nil, nil
		}
	}
	var displaced *Message
	if op.MailboxCapacity {
		displaced, _ = s.capacityDisplacement(op)
		if displaced != nil {
			displaced.State = MsgStateDisplaced
			displaced.TerminalAt = now
		}
		return s.finishSend(l, to, op, now, digest, displaced)
	}
	depth := nonTerminalCount(s, to.ID)
	if op.QueueDebt {
		depth += s.AcceptedDebtCount(to.ID)
	} // recorded opt-in preserves old send folds
	if depth >= s.Limits.MaxMailboxDepth {
		// A notify may displace the oldest displaceable notify; nothing
		// expecting an answer is ever displaced (SPEC §8).
		displaced = s.oldestDisplaceableNotify(to.ID)
		if op.MsgType != MsgNotify || displaced == nil {
			return nil, nil, ErrMailboxFull
		}
		displaced.State = MsgStateDisplaced
		displaced.TerminalAt = now
	}
	return s.finishSend(l, to, op, now, digest, displaced)
}

func (s *State) finishSend(
	l, to *Agent, op *Op, now time.Time, digest string, displaced *Message,
) (Result, []Event, error) {
	expecting := op.MsgType == MsgQuestion || op.MsgType == MsgRequest
	var deadline time.Time
	var responseWindow time.Duration
	if expecting {
		maxD := s.Limits.MaxDeadline
		if to.Kind == KindPersistent {
			maxD = s.Limits.MaxDeadlineDormant // dormancy-aware ceiling
		}
		d := s.Limits.DefaultDeadline
		if op.DeadlineSec > 0 {
			// Clamp in SECONDS, before converting to a Duration.
			//
			// The multiply happened first, so a large positive deadline_s
			// overflowed int64 nanoseconds and came out NEGATIVE: min() then
			// happily chose it over the ceiling, and the wire accepted MaxInt64
			// and returned a deadline one second in the PAST. The next sweep
			// expires a question that was just asked, which reads to the sender
			// as an agent that ignored them.
			//
			// Comparing seconds first cannot overflow: maxD is hours, so the
			// bound fits in an int with room to spare.
			maxSec := int(maxD / time.Second)
			if op.DeadlineSec < maxSec {
				d = time.Duration(op.DeadlineSec) * time.Second
			} else {
				d = maxD
			}
		}
		responseWindow = d
		deadline = now.Add(d)
		if op.DeliveryStart {
			deadline = time.Time{}
		}
	}
	serial := s.Serial + 1
	m := &Message{
		Serial: serial, From: l.ID, To: to.ID, Type: op.MsgType, Body: op.Body,
		State: MsgStatePending, Deadline: deadline, Attachments: op.Attachments,
		SentAt: now, Choices: op.Choices, Grant: op.Grant, Adopt: op.Adopt, Milestones: op.Milestones, Tracked: op.Track,
		RequestPriority: op.RequestPriority,
	}
	if expecting && op.DeliveryStart {
		m.ResponseWindowSec = int(responseWindow / time.Second)
		ceiling := 7 * 24 * time.Hour
		if responseWindow > ceiling {
			ceiling = responseWindow
		}
		m.NeverDeliveredAt = now.Add(ceiling)
	}
	if op.Recovery != nil {
		effect := *op.Recovery
		m.Recovery = &effect
	}
	if op.Merge != nil {
		effect := *op.Merge
		m.Merge = &effect
	}
	s.Messages[serial] = m
	s.mailChanged()
	evs := []Event{{Type: "message.sent", Agent: l.ID, To: to.ID, Data: map[string]any{
		"msg_type": op.MsgType, "from": l.ID, "attachments": len(op.Attachments),
	}}}
	if displaced != nil {
		evs = append(evs, Event{
			Type: "message.displaced", Agent: to.ID, To: displaced.From,
			Data: map[string]any{"msg_serial": displaced.Serial},
		})
	}
	if op.OpID != "" {
		s.Dedup[dedupKey(l.ID, op.OpID)] = &DedupRec{
			Agent: l.ID, ID: op.OpID, Digest: digest, Serial: serial,
			Activation: l.Activation, At: now,
		}
	}
	res := Result{"ok": true, "msg_serial": serial}
	if len(op.Supersedes) != 0 {
		evs = append(evs, s.supersedeAsks(l, op, serial, now)...)
		addSupersededResult(res, op)
	}
	if expecting {
		if op.DeliveryStart {
			res["response_window_s"] = m.ResponseWindowSec
			res["deadline_pending"] = true
			res["never_delivered_at"] = m.NeverDeliveredAt
			res["deadline_note"] = "The response window begins on first recipient awareness " +
				"and does not pause if the recipient later closes."
		} else {
			res["deadline"] = deadline
		}
	}
	if n := s.sleepingNote(to); n != "" {
		res["note"] = n
	}
	return res, evs, nil
}

// oldestDisplaceableNotify picks the notify a full mailbox gives up for a new
// one. ONLY FROM THE MAIL THAT COUNTS: capacity excludes a previous occupant's
// mail below the watermark, and this picked from all of it, so a notify to a
// full mailbox displaced an invisible predecessor notify, freed no counted
// slot, and landed anyway. With capacity two the replacement held three, and
// every further predecessor notify allowed one more. Found by the pre-release
// review, round twenty-six.
func (s *State) oldestDisplaceableNotify(agent string) *Message {
	var oldest *Message
	floor := s.mailFloor(agent)
	for _, m := range s.MailTo(agent) {
		if m.To == agent && m.Type == MsgNotify &&
			(m.Serial >= floor || s.adoptedFor(m, agent)) &&
			(m.State == MsgStatePending || m.State == MsgStateDelivered) {
			if oldest == nil || m.Serial < oldest.Serial {
				oldest = m
			}
		}
	}
	return oldest
}

func (s *State) applyRespond(l *Agent, op *Op, now time.Time) (Result, []Event, error) {
	if err := s.checkMergeAdoptionRecords(op); err != nil {
		return nil, nil, err
	}
	if op.Disposition == "accept" || op.Disposition == "flag" {
		return s.applyReview(l, op, now) // the SENDER's side of a task
	}
	m, ok := s.Messages[op.MsgSerial]
	if !ok || m.To != l.ID {
		hint := "check your inbox"
		if op.Disposition == "done" {
			// The one disposition aimed at a FINISHED message, so the one
			// most likely to find it already swept: before keep_owed an
			// approval was gone in fifteen minutes, and after it one is kept
			// for a day. Either way nothing is owed any more.
			hint = "nothing to close: a request you approved is kept, and counted as owed, " +
				"for a day after approval, and this one is no longer on the board. If the " +
				"requester needs to hear it is delivered, send them a notify"
		}
		return nil, nil, errf("E_NO_MESSAGE", hint, "no message %d addressed to you", op.MsgSerial)
	}
	switch op.Disposition {
	case "queue":
		return s.applyQueue(l, m, op, now)
	case "done":
		// After approval, which is terminal for every other disposition.
		return s.applyDone(m, op, now)
	case "progress":
		return s.applyProgress(m, op, now)
	}
	// A sleeping Mac's monotonic clock once kept a question live past its wall
	// deadline: the writer accepted its answer, but cold replay expired it first
	// and refused the recorded answer. Preserve that accepted history without
	// editing the ledger. Only answers to active-recipient expired questions
	// may replace expiry; requests (including grants) and other verdicts stay final.
	lateAnswer := m.Type == MsgQuestion && m.State == MsgStateExpiredSilent && op.Disposition == "answer"
	startingQueued := m.State == MsgStateQueued && (op.Disposition == "approve" || op.Disposition == "decline")
	if m.Terminal() && !lateAnswer && !startingQueued {
		return nil, nil, errf("E_MSG_FINAL", finalResponseHint(m), "message %d already %s", m.Serial, m.State)
	}
	if len(op.Body) > s.Limits.MaxBodyBytes {
		return nil, nil, errTooLarge("response body", s.Limits.MaxBodyBytes)
	}
	var st string
	switch op.Disposition {
	case "answer":
		if m.Type != MsgQuestion {
			return nil, nil, errf("E_BAD_DISPOSITION", messageDispositionHint(m), "cannot answer a %s", m.Type)
		}
		st = MsgStateAnswered
	case "approve", "deny":
		if m.Type != MsgRequest {
			return nil, nil, errf(
				"E_BAD_DISPOSITION", messageDispositionHint(m), "cannot %s a %s", op.Disposition, m.Type,
			)
		}
		st = map[string]string{"approve": MsgStateApproved, "deny": MsgStateDenied}[op.Disposition]
	case "decline":
		if !m.Expecting() {
			return nil, nil, errf(
				"E_BAD_DISPOSITION", messageDispositionHint(m), "cannot decline a %s", m.Type,
			)
		}
		st = MsgStateDeclined
	default:
		return nil, nil, errf(
			"E_BAD_DISPOSITION", messageDispositionHint(m), "unknown disposition %q", op.Disposition,
		)
	}
	granted, adopted, err := s.decideRequestEffects(m, op, st)
	if err != nil {
		return nil, nil, err
	}
	if err := declareMilestones(m, op, st); err != nil {
		return nil, nil, err
	}
	if m.ResponseWindowSec > 0 && m.Deadline.IsZero() {
		m.DeliveredAt = s.Serial + 1
		m.DeliveredTime = now
		startResponseClock(m, now)
	}
	m.State = st
	if op.QueueDebt {
		m.QueueDebt = true
	}
	if startingQueued {
		m.QueueRank = 0
		m.OutcomeReadAt = 0
		s.setQueueOrder(s.TaskQueue(m.To), l.ID, now)
	}
	if lateAnswer {
		m.ExpireDetail = ""
		m.OutcomeReadAt = 0 // reading the expiry was not reading this new answer
	}
	m.Response = op.Body
	m.Consumed = true // responding proves receipt (SPEC §8)
	m.TerminalAt = now
	m.RespondedAt = s.Serial + 1
	res := Result{"ok": true, "state": st}
	if st == MsgStateApproved && m.Owed(now) {
		res["obligation"] = "approve means I'll do it: you now owe this work. When delivered, " +
			"respond(msg_serial:" + strconv.FormatUint(m.Serial, 10) + ", disposition:\"done\", body:..., deliverable:...). " +
			"For permission rather than work, send type:question with choices."
	}
	// Say when the answer has nowhere to go.
	//
	// An agent that asked a question can close its agent while the answer is
	// being composed, and a closed agent never comes back. The response is
	// recorded, the event is addressed to an agent that will never read it, and
	// this returned a bare {"ok": true}: a confident, specific and false
	// statement of the kind that costs the next agent an hour. It cannot be
	// prevented (the asker left mid-thought, which is allowed) but it can be
	// reported, so the responder stops waiting for a follow-up and does not
	// treat the exchange as closed by agreement.
	asker := s.Agents[m.From]
	if asker != nil && asker.Status == StatusArchived {
		// Idle, not gone: the row and its mailbox are kept so it can resume
		// to exactly this. Said so, rather than "closed", which is the
		// story the responder was told about an agent that had merely gone
		// quiet (pre-release review, round five).
		res["note"] = "recorded; " + m.From + " is archived (idle for a long time, not " +
			"closed) and reads this if it resumes, which its credential still allows"
	}
	if asker.Retired() {
		res["delivered"] = false
		// Two ways to have no reader, and they are not the same news. A closed
		// agent chose to leave; a purged one was swept after its retention
		// window, and its address was retired with it precisely so this answer
		// could not be handed to whoever registered that name next.
		if IsRetiredSender(m.From) {
			res["note"] = "recorded, but the agent that asked this was purged after its " +
				"retention window. Nobody will read this answer, and the name is free " +
				"again: an agent using it now is a different one"
		} else {
			res["note"] = "recorded, but " + m.From + " closed its agent before this arrived. " +
				"nobody will read this answer, and no follow-up is coming"
		}
	}
	evs := []Event{{Type: "message." + st, Agent: l.ID, To: m.From, Data: map[string]any{
		"msg_serial": m.Serial,
	}}}
	if startingQueued {
		evs = append(evs, s.queueEvents(s.TaskQueue(l.ID), l.ID, "message.queue_changed", 0)...)
	}
	if granted != nil && m.Grant == PermRelocate {
		// A permission, not a role: added beside whatever role the agent
		// holds. Reported under its own key, because the engine reads
		// "granted" as a ROLE a person set and pins it against dibs.toml.
		if !granted.HasPermission(PermRelocate) {
			granted.Permissions = append(granted.Permissions, PermRelocate)
		}
		res["granted_permission"], res["to"] = m.Grant, granted.ID
		evs[0].Data["granted"] = m.Grant
		evs = append(evs, Event{
			Type: "agent.permission_changed", Agent: granted.ID,
			Data: map[string]any{"permission": m.Grant, "held": true, "via": "approved_request"},
		})
		granted = nil
	}
	if granted != nil {
		granted.Role = m.Grant
		res["granted"], res["to"] = m.Grant, granted.ID
		// On the message event too, not only in the result. The result reaches
		// the RESPONDER; the requester learns about this from the event, and
		// "approved" without "you are now coordinator" is the half that does not
		// tell them what changed.
		evs[0].Data["granted"] = m.Grant
		evs = append(evs, Event{
			Type: "agent.role_changed", Agent: granted.ID,
			Data: map[string]any{"role": m.Grant, "via": "approved_request"},
		})
	}
	if st == MsgStateApproved && m.Recovery != nil {
		recovered, events := s.applyRecovery(m.Recovery, op.RecoveryActor, op.RecoveryDeclarationTimes, now)
		res["recovered"] = recovered
		evs[0].Data["recovered_from"], evs[0].Data["recovered_into"] = m.Recovery.From, m.Recovery.Into
		evs = append(evs, events...)
	}
	if st == MsgStateApproved && m.Merge != nil {
		merged, events := s.mergeSupported(m.Merge.From, m.Merge.Into, op.MergeActor, now)
		closed, err := s.resolveMergeAdoptions(op, m.Merge.From, m.Merge.Into, now)
		if err != nil {
			return nil, nil, err
		}
		events = append(events, closed...)
		res["merged"] = merged
		evs[0].To = m.From // a requester that was the source now belongs to the survivor
		evs[0].Data["merged_from"], evs[0].Data["merged_into"] = m.Merge.From, m.Merge.Into
		evs = append(evs, events...)
	}
	if adopted != nil {
		evs = s.applyRequestedAdoption(m, op, adopted, res, evs, now)
	}
	return res, evs, nil
}

// applyAckMessage: pending/delivered → acked (terminal + consumed for
// notify/handoff); on already-terminal mail it is the consumption transition
// (SPEC §8).
func (s *State) applyAckMessage(l *Agent, op *Op, now time.Time) (Result, []Event, error) {
	if op.NotifyThroughSerial != 0 {
		return s.applyBulkFYI(l, op, now)
	}
	m, ok := s.Messages[op.MsgSerial]
	if !ok || m.To != l.ID {
		return nil, nil, ErrNoMessage(op.MsgSerial, l.TruncatedBefore)
	}
	if m.Terminal() {
		if m.Consumed {
			return Result{"ok": true, "state": m.State, "consumed": true}, nil, nil
		}
		m.Consumed = true
		return Result{"ok": true, "state": m.State, "consumed": true},
			[]Event{{
				Type: "message.consumed", Agent: l.ID, To: m.From,
				Data: map[string]any{"msg_serial": m.Serial},
			}}, nil
	}
	// Ack can be the first authenticated awareness of a new question/request;
	// callers need not retrieve the body through a separate inbox call first.
	if m.State == MsgStatePending && m.ResponseWindowSec > 0 && m.Deadline.IsZero() {
		m.DeliveredAt = s.Serial + 1
		m.DeliveredTime = now
		startResponseClock(m, now)
	}
	m.State = MsgStateAcked
	m.AckedAt = s.Serial + 1
	if op.NotifyConsumption != "" {
		m.NotifyConsumption = op.NotifyConsumption
	}
	if !m.Expecting() { // acked is terminal + consumed for notify/handoff
		m.Consumed = true
		m.TerminalAt = now
	}
	return Result{"ok": true, "state": MsgStateAcked},
		[]Event{{Type: "message.acked", Agent: l.ID, To: m.From, Data: map[string]any{"msg_serial": m.Serial}}}, nil
}

func (s *State) applyClaim(l *Agent, op *Op, now time.Time) (Result, []Event, error) {
	if l.AckedSerial == 0 {
		return nil, nil, ErrMustAck
	}
	if op.Mode != ClaimShared && op.Mode != ClaimExclusive {
		return nil, nil, errf("E_BAD_MODE", "use shared|exclusive", "unknown claim mode %q", op.Mode)
	}
	if len(op.Path) > s.Limits.MaxPathBytes || len(op.Note) > s.Limits.MaxNoteBytes {
		return nil, nil, errTooLarge("path/note", s.Limits.MaxPathBytes)
	}
	path := CleanPath(op.Path)
	repoPath := repoPathOf(l, path)
	overlaps := s.overlapping(l, path, repoPath, l.ID)
	// SPEC §9 matrix: exclusive refused on ANY overlap; shared refused only
	// under exclusive.
	granted := true
	if op.Mode == ClaimExclusive && len(overlaps) > 0 {
		granted = false
	} else {
		for _, c := range overlaps {
			if c.Mode == ClaimExclusive {
				granted = false
				break
			}
		}
	}
	ov := make([]map[string]any, 0, len(overlaps))
	for _, c := range overlaps {
		row := map[string]any{"agent": c.Agent, "path": c.Path, "mode": c.Mode, "note": c.Note}
		// WHICH RULE FIRED, because the two send a reader somewhere different.
		// An absolute overlap means "that path, on this filesystem"; a repository
		// overlap means "the same tracked file, under another root", and a person
		// told only the holder's path would go and look at a directory that has
		// nothing to do with the one they asked about.
		if rule, _ := s.claimOverlap(l, path, repoPath, c); rule == OverlapByRepo {
			row["rule"] = OverlapByRepo
			row["repo_path"] = c.RepoPath
		}
		ov = append(ov, row)
	}
	if !granted {
		return Result{"granted": false, "overlaps": ov},
			[]Event{{Type: "claim.conflict_noted", Agent: l.ID, Data: map[string]any{"path": path, "mode": op.Mode}}}, nil
	}
	for _, c := range s.Claims {
		if c.Agent == l.ID && c.Path == path { // renewal (ledgered: drives expiry)
			// RepoPath with them: a renewal restates the claim, and an agent that
			// moved between checkouts since acquiring it would otherwise keep a
			// portable name derived from where it used to be. AND the repository
			// and host that path is relative to, together: restating the path
			// alone combined a new relative name with the old project, so a
			// holder that moved projects at one absolute path renewed a claim
			// on the project it had left. Round three of the pre-release review.
			c.Renewed, c.Mode, c.Note = now, op.Mode, op.Note
			c.RepoPath, c.Repo, c.Host = repoPath, repoIdentityOf(l), hostOf(l)
			return Result{"granted": true, "renewed": true, "overlaps": ov},
				[]Event{{Type: "claim.renewed", Agent: l.ID, Data: map[string]any{"path": path, "mode": op.Mode}}}, nil
		}
	}
	mine, total := 0, len(s.Claims)
	for _, c := range s.Claims {
		if c.Agent == l.ID {
			mine++
		}
	}
	if mine >= s.Limits.MaxClaimsPerAgent || total >= s.Limits.MaxClaimsGlobal {
		return nil, nil, errf("E_CLAIM_LIMIT", "release claims you no longer need", "claim limit reached (%d/agent, %d "+
			"global)", s.Limits.MaxClaimsPerAgent, s.Limits.MaxClaimsGlobal)
	}
	cl := &Claim{
		Agent: l.ID, Path: path, RepoPath: repoPath, Repo: repoIdentityOf(l), Host: hostOf(l),
		Mode: op.Mode, Note: op.Note, Acquired: now, Renewed: now,
	}
	s.Claims = append(s.Claims, cl)
	cl.AcquiredSerial = s.Serial + 1
	return Result{"granted": true, "overlaps": ov},
		[]Event{{Type: "claim.acquired", Agent: l.ID, Data: map[string]any{
			"path": path, "mode": op.Mode, "note": op.Note,
		}}}, nil
}

func (s *State) applyRelease(l *Agent, op *Op) (Result, []Event, error) {
	path := CleanPath(op.Path)
	for i, c := range s.Claims {
		if c.Agent == l.ID && c.Path == path {
			s.Claims = append(s.Claims[:i], s.Claims[i+1:]...)
			return Result{"ok": true},
				[]Event{{Type: "claim.released", Agent: l.ID, Data: map[string]any{"path": path}}}, nil
		}
	}
	return nil, nil, errf("E_NO_CLAIM", "list claims via the board", "no claim on %q", path)
}

// applyMarkDelivered: ledgered pending→delivered receipts, idempotent.
func (s *State) applyMarkDelivered(op *Op, now time.Time) (Result, []Event, error) {
	var evs []Event
	for _, serial := range op.MsgSerials {
		m, ok := s.Messages[serial]
		if !ok || m.State != MsgStatePending {
			continue
		}
		m.State = MsgStateDelivered
		m.DeliveredAt = s.Serial + 1
		// `now` is the ledgered timestamp on replay, so this reconstructs
		// identically rather than stamping the moment of replay.
		m.DeliveredTime = now
		startResponseClock(m, now)
		evs = append(evs, Event{
			Type: "message.delivered", Agent: m.To, To: m.From,
			Data: map[string]any{"msg_serial": m.Serial},
		})
	}
	if len(evs) == 0 {
		return Result{"changed": false}, nil, nil
	}
	s.finish(&evs, now)
	return Result{"changed": true}, evs, nil
}

// startResponseClock is only for the new send op shape. A historical message
// has a zero response window and keeps its send-time deadline on replay.
func startResponseClock(m *Message, now time.Time) {
	if m.ResponseWindowSec > 0 && m.Deadline.IsZero() {
		m.Deadline = now.Add(time.Duration(m.ResponseWindowSec) * time.Second)
	}
}
