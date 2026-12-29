// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// AnnounceRetry is how often an unacknowledged announcement is put back in
// front of an agent (SPEC-CHANNELS.md §7). Long enough that it does not read as
// a stuck loop, short enough that a member who ignored it hears again within a
// few turns.
const AnnounceRetry = 120 * time.Second

// strict drops the keys that are Dibs' own diagnosis rather than hook output,
// and the keys the caller's schema for THIS EVENT does not accept.
//
// Codex validates a hook's JSON against a schema with deny_unknown_fields, and
// the schema is per event: one extra key fails the whole parse, so the hook is
// reported FAILED and nothing it carried is used. Claude Code ignores keys it
// does not know, which is why `agent` and `queued` were free there and are not
// here.
//
// PER EVENT, and getting that wrong cost every Codex Stop delivery Dibs ever
// made. This used one list for all events: the universal keys plus
// hookSpecificOutput, with decision and reason dropped as "Claude Code's way of
// continuing a turn, meaningless to Codex". Codex's Stop output is the exact
// reverse. Read at the installed tag, rust-v0.159.2, and unchanged back to
// 0.153: Stop and SubagentStop accept decision and reason and have no
// hookSpecificOutput, so the reply Dibs sent at a Codex Stop carried the one
// key that fails the parse and had the two that continue a turn removed. The
// mail was marked announced and the agent was never told. Found while
// designing continuation for k7-dev, whose workers stopped with work queued.
// codexHookKeys is the table; when Codex adds an event, read its
// `<event>.command.output.schema.json` and add a row.
//
// Measured against a running daemon, for the diagnostic keys: hook_poll on an
// event that cannot carry news returns exactly {"agent":…,"queued":…}, both
// rejected. The reasoning behind those, that "the agent was not told" and
// "there was nothing to tell" must not look alike, is kept in the daemon log.
func (e *Engine) hookOutput(out core.Result, strict bool, event string) core.Result {
	if !strict {
		return out
	}
	allowed := codexHookKeys(event)
	for k := range out {
		switch {
		case allowed[k]:
		case k == "decision" || k == "reason" || k == "hookSpecificOutput":
			// A way of carrying the news that this event's schema does not
			// have. Dropped without the line below: the same news travels in
			// the key this event does accept (addDelivery selects it), so
			// nothing is lost and saying so would be a false alarm.
			delete(out, k)
		case k == "agent" || k == "queued":
			// Resolution and deliberate deferral are diagnoses, not delivery
			// text. Held information still reaches the next activation; INFO
			// made a successful hook look as though it had lost that news.
			slog.Debug("strict hook omits Dibs diagnosis",
				"event", event, "field", k, "value", out[k])
			delete(out, k)
		default:
			// Unknown unsupported fields remain visible at INFO. "field"
			// names a JSON member; "key" would be redacted as a credential.
			slog.Info("dropped from a strict hook response: the caller's schema "+
				"cannot carry it, and it is not nothing",
				"event", event, "field", k, "value", out[k])
			delete(out, k)
		}
	}
	return out
}

// codexHookKeys is what Codex's output schema accepts for a hook event, read
// from codex-rs/hooks/schema/generated at rust-v0.159.2 (unchanged since
// 0.153). An event this table does not name gets the universal keys and
// hookSpecificOutput, which is what SessionStart takes.
func codexHookKeys(event string) map[string]bool {
	keys := map[string]bool{"continue": true, "stopReason": true, "suppressOutput": true, "systemMessage": true}
	switch event {
	case "Stop", "SubagentStop":
		keys["decision"], keys["reason"] = true, true
	case "UserPromptSubmit", "PreToolUse", "PostToolUse":
		keys["decision"], keys["reason"], keys["hookSpecificOutput"] = true, true, true
	default:
		keys["hookSpecificOutput"] = true
	}
	return keys
}

// announceHookSession records the session a hook arrived from, whichever hook
// TOOL the harness bound.
//
// The announced-session join is how an agent learns the identifier its own
// harness uses, and it is the only source of the thread id that [wake.exec]
// resumes. It was fed by hook_session alone. The Claude Code plugin binds four
// tools and so had one; the Codex plugin binds hook_poll and only hook_poll, so
// a Codex thread announced nothing, no agent ever adopted its uuid, and the
// wake command had no thread to resume. The feature could not reach the one
// harness it was built for, and every unit test passed, because they all built
// an agent that already held the alias.
//
// A hook arriving here already carries everything the announcement needs, and
// it is a hook by construction, so recording it belongs at this level rather
// than in each plugin's json, where the next harness would forget it again.
// The children map is engine-ephemeral and rebuildable, so nothing here reaches
// the fold.
//
// Callers hold the writer loop: noteChild is not safe off it.
func (e *Engine) announceHookSession(sessionID, cwd, event string) {
	e.announceHookSessionFrom(sessionID, cwd, event, "")
}

// announceHookSessionFrom is announceHookSession with the machine the hook
// came from, kept on the announcement so the directory inference can tell
// this machine's sessions from another's.
func (e *Engine) announceHookSessionFrom(sessionID, cwd, event, host string) {
	if sessionID == "" {
		return
	}
	child := Child{SessionID: sessionID, CWD: cwd, Host: host, State: StateForEvent(event)}
	switch event {
	case "Stop", "SessionStart", "SessionEnd":
		child.mailHook = event
	}
	e.noteChild(child, time.Now())
}

// hookWakeTerms decides whether there is anything worth a turn, and whether
// somebody is blocked on it.
//
// The DECISION, separated from HookPoll so a guard can reach it. Written inline
// it could only be restated by a test, and the test that existed did restate
// it: it computed `waiting` itself, passed it to deliverToModel twice, and so
// stayed green with the real term deleted from the expression above. That term
// is the whole approval fix, and its regression test could not see it go.
//
// waiting is counted SEPARATELY from notices and added to both results on
// purpose. `notices_wake = false` trades latency for tokens on "somebody joined
// your space"; it silently also stopped an agent being woken when a human
// approved the request it had asked for and stopped for. An answer you are
// blocked on is the definition of urgent, so it survives that switch and
// reaches an `urgent` operator too.
func hookWakeTerms(unreadWakes, announced, notices, waiting int, someoneWaiting bool) (fresh, blocked bool) {
	fresh = unreadWakes > 0 || announced > 0 || notices > 0 || waiting > 0
	blocked = someoneWaiting || announced > 0 || notices > 0 || waiting > 0
	return fresh, blocked
}

// noteTurnState records what the harness just said about this agent's turn, in
// BOTH directions.
//
// The waker treats recent contact as proof of a live agent, and it has to: an
// idle lease says nothing, because it lapses in 45 minutes. But recency alone
// is wrong in the ordinary case, which is a turn that ends seconds after its
// last call. For the rest of the cooldown that agent read as running, so
// blocking mail arriving in the window got no wake, and maybeWake fires once
// per event and never retries: the message simply waited for a human. A longer
// configured cooldown widens the hole rather than making it safer.
//
// A finishing hook is the harness saying the turn is over, which is exactly the
// fact recency was standing in for.
//
// AND A STARTING HOOK RETRACTS IT. The first version recorded only the stop,
// which turned one true statement into a permanent one: after Stop, a new turn
// began, its SessionStart resolved to the same agent, and the stale verdict
// still won until the model happened to make an authenticated call. Blocking
// mail arriving in that window resumed a thread that was already running, which
// is the duplicate activation the recency guard exists to prevent, reintroduced
// by the fix for the opposite bug. A running event is newer information and
// replaces the older one rather than sitting beside it.
//
// FROM THE CURRENT THREAD ONLY. A hook carries the session it fired for, and
// the row retains every thread it was ever bound to, so a late Stop or
// SessionEnd from a thread the agent has LEFT resolved to the same row and
// overwrote the liveness verdict of the thread it moved to: the recency guard
// then read the running thread as finished and let the next blocking message
// launch a second activation on it. The subscription and routing paths already
// measure a thread against the current session; this one did not. Found by the
// pre-release review, round sixty-four.
func (e *Engine) noteTurnState(l *core.Agent, sessionID, event string) bool {
	if l == nil || !l.SessionIsCurrent(sessionID) {
		return false
	}
	var finishingRecorded bool
	state := StateForEvent(event)
	if event == "PreToolUse" || event == "PostToolUse" {
		state = "running"
	}
	switch state {
	case "finished":
		if e.turnEnded == nil {
			e.turnEnded = map[string]time.Time{}
		}
		e.turnEnded[l.ID] = time.Now()
		if event == "Stop" || event == "SessionEnd" {
			finishingRecorded = e.noteFinishingHook(l, e.turnEnded[l.ID])
		}
		e.noteSocketIdle(l, e.turnEnded[l.ID])
		if event == "Stop" {
			e.releaseUnreadQueuedOffer(l)
			e.reconsiderUsagePeer(l, e.turnEnded[l.ID])
		}
	case "running":
		// The stop is retracted, and liveness recorded.
		//
		// Deleting the stop is not enough on its own: recentlyInTouch reads
		// the agent as running only while its last contact is inside the
		// cooldown, and a turn that starts after a longer idle has no such
		// contact, so a question arriving before the model's first Dibs call
		// launched a wake against the thread that had just started. A starting
		// hook IS contact, on the connection the model already holds, so it
		// stands in for liveness exactly as an authenticated call does. Found
		// by the pre-release review, round sixty-four. (The turnEnded map is
		// still only deleted from, never stamped: that clock races the contact
		// clock, and this stamps the contact clock itself.)
		delete(e.turnEnded, l.ID)
		e.seen[l.ID] = time.Now()
		e.noteSocketBusy(l, e.seen[l.ID])
		e.closeClaudeRelayOnTurn(l, e.seen[l.ID])
		if event == "SessionStart" || event == "UserPromptSubmit" {
			// Key by the same resolved thread the queue plan substitutes into
			// argv. A current hook may instead name a non-UUID session alias.
			wakeexec.NoteQueuePrompt(threadIDOf(l), e.seen[l.ID])
			e.wakers.mu.Lock()
			if e.wakers.queuedPrompt == nil {
				e.wakers.queuedPrompt = map[string]time.Time{}
			}
			e.wakers.queuedPrompt[l.ID] = e.seen[l.ID]
			e.wakers.mu.Unlock()
			e.noteSocketTurnStart(l, e.seen[l.ID])
		} else {
			e.confirmSocketOffer(l, e.seen[l.ID])
		}
	case "blocked":
		// Waiting for a permission response is still the current turn.
		e.noteSocketBusy(l, time.Now())
	}
	return finishingRecorded
}

// HookPoll answers a harness lifecycle hook: "is there anything this session
// needs to know?" It is the subprocess-free wake path. Claude Code's
// `type: "mcp_tool"` hook calls it on the connection the model already holds,
// and the string returned here is injected into the model's context.
//
// It takes a session id rather than an agent token because a hook knows
// "${session_id}" from its own input and has nowhere safe to keep a token. That
// is not a weaker credential: the MCP connection is already authenticated, and
// the session id only selects WHICH mailbox on that authenticated connection.
//
// Nothing is consumed. Mail stays in the inbox until the agent reads and acts on
// it with its own token, so a hook firing can never silently swallow a message.
func (e *Engine) HookPoll(
	ctx context.Context, sessionID, event, cwd string, stopActive, strict bool,
) (core.Result, error) {
	return e.HookPollFrom(ctx, sessionID, event, cwd, "", stopActive, strict)
}

// HookPollFrom is HookPoll with the machine the hook came from, which decides
// which holder of a repeated bridge session id is the caller
// (core.AgentForHookOn).
func (e *Engine) HookPollFrom(
	ctx context.Context, sessionID, event, cwd, host string, stopActive, strict bool,
) (core.Result, error) {
	// An id this machine used to answer to is this machine: a bridge that
	// survived the adoption goes on asserting it, its registration was
	// canonicalised, and its hooks have to resolve against the same
	// machine or they find nobody. Round thirty-six of the pre-release
	// review; see SetHostAliases.
	host = e.canonicalHost(host)
	// As the fold spelled the cwd it is matched against, and only for a
	// caller on this machine: see foldFor.
	cwd = e.foldFor(host, cwd)
	desktop := e.observeClaudeStart(sessionID, host, event)
	announce := func() {
		e.rebindClaudeDesktop(desktop, nil)
		e.announceHookSessionFrom(sessionID, cwd, event, host)
	}
	return e.query(ctx, func() core.Result {
		l, allowed := e.resolveHookPoll(ctx, sessionID, cwd, host, announce)
		if !allowed {
			return unresolvedSession("", event)
		}
		// ANY HOOK AT ALL IS PROOF OF LIFE, and this is the one place every
		// hook passes through.
		//
		// A Stop says this session exists and has just taken a turn. That is
		// exactly what the board needs in order to decide liveness for itself,
		// and exactly what it must not read as "busy", which is why it lands
		// here and not in `seen`: `seen` answers "would a wake collide with a
		// running turn", and a finished turn is when a wake SHOULD go.
		//
		// Not keyed on StateForEvent, deliberately. An unrecognised event is
		// still a hook, still arrived from a live session, and still proves
		// the thing being measured. Keying on the recognised states would
		// leave a thin accidental path on which the daemon holds evidence it
		// declines to use, which is the defect this whole change is about.
		e.noteHookAlive(l)
		e.noteHookFor("poll", l, cwd, host)
		finishingRecorded := e.noteTurnState(l, sessionID, event)
		e.noteBoardHook(l, sessionID, event)
		e.logHookResolution(sessionID, cwd, event, host, l, strict, finishingRecorded)
		if l == nil {
			// A session that resolves to nobody may still BE somebody, returning.
			//
			// This is the gap that made persistent agents unwakeable, which is the
			// one thing they exist for. AgentForHook matches on session id; a
			// persistent agent that registered yesterday has a session id that
			// died with yesterday's process, so a new session of the same agent
			// matches nothing and the hook injects nothing. It cannot register
			// itself out of that, because knowing to reattach is the thing it
			// would have been told.
			//
			// Measured: three messages sat unread for an agent whose human was
			// actively using it, with hooks correctly installed and firing, and
			// the wake path reaching nobody on every turn.
			//
			// So an unresolved session is offered a POINTER, never mail. Names
			// only, and only for agents in this working directory: no counts, no
			// senders, no bodies, nothing that attributes one agent's traffic to
			// a session that has not proved it is that agent. That distinction is
			// load-bearing, and the reason AgentForHook refuses the directory
			// fallback in the first place is that an earlier version handed a
			// stranger another agent's mail including its text.
			//
			// The agent's own re-registration is still what unlocks delivery. This
			// only tells it that re-registering is worth doing.
			// Not an error when there is nothing to say: most sessions have no
			// agent, and a hook that fails noisily on every turn would be worse
			// than useless.
			return unresolvedSession(e.reattachHint(sessionID, cwd, host, time.Now()), event)
		}
		// A HOOK FROM A THREAD THE AGENT HAS LEFT DELIVERS NOTHING. noteTurnState
		// already refuses to record such a hook's turn state; delivering to it
		// is the same error one step on. A late Stop from the old thread A,
		// after the agent moved to B, resolves to the same row through a
		// retained alias and would be handed the digest and spend a pending
		// notify's one-shot wake, and B would never hear of it. The mail stays;
		// it is the current activation's to receive. A hook that names no
		// session, or names the current one, delivers as before. Found by the
		// pre-release review, round sixty-six.
		if !l.SessionIsCurrent(sessionID) {
			return e.hookOutput(core.Result{"agent": l.ID}, strict, event)
		}
		// Before the no-news return below, which is where most prompts end.
		e.notePromptFrom(l.ID, event)
		if event == "UserPromptSubmit" {
			return e.passiveHookOutput(l, event, strict)
		}
		mail := e.pendingMail(l.ID, time.Now())
		// The agent's own copy carries the mail; `mail` above is metadata only.
		quoteBudget := mailQuoteBudget
		agentMail, fyis := e.freshMailPresentation(l.ID, time.Now(), &quoteBudget)
		announced, announceKeys := e.dueAnnouncements(l.ID, time.Now())
		// Things done TO this agent that it cannot have inferred: admitted by a
		// director, promoted from a queue, evicted. Silent until now: an agent
		// told "awaiting_director" had no way to learn the wait had ended.
		notices := e.pendingNotices(l.ID)
		modelNotices, noticeKeys, outcomeThrough := e.dueNoticeLinesBudget(l.ID, time.Now(), &quoteBudget)
		if len(mail) == 0 && len(announced) == 0 && len(notices) == 0 {
			return e.quietHookOutput(l, event, stopActive, strict)
		}
		if event == "" {
			event = "Stop"
		}
		out := core.Result{}
		// Natural activations can carry fresh information under the operator's
		// situational-notice setting. Stop applies the shared typed actionable
		// cause below: information alone cannot buy another model turn.
		noticesCount := e.situationalCount(len(modelNotices))
		// A notice somebody is WAITING on is not situational awareness, and the
		// switch above was never meant to cover it. `notices_wake = false`
		// trades latency for tokens on "somebody joined your space"; it also,
		// silently, stopped an agent being woken when a human APPROVED the
		// request it had asked for and stopped for. Reported by the operator,
		// who approved one and then had to go and tell the agent by hand.
		//
		// Counted separately and added to both terms, so it survives the switch
		// and reaches an `urgent` operator too: an answer you are blocked on is
		// the definition of urgent.
		waiting := e.dueBlockingNotices(l.ID, time.Now())
		// Computed, not consumed. The wake is only spent below, if this event
		// is one that can actually carry it. See wakeKeys.
		now := time.Now()
		wake := e.wakeKeys(l.ID, now)
		fresh, blocked := hookWakeTerms(len(wake), len(announced), noticesCount,
			waiting, e.somebodyIsWaiting(l.ID))
		fresh, blocked = e.hookDeliveryCauses(l, event, now, fresh, blocked)
		if e.deliverToModel(event, fresh, blocked, stopActive) {
			// Marked on DELIVERY, and that is a deliberate trade rather than an
			// oversight, so it is written down here and in SECURITY.md.
			//
			// hook_poll takes no token, so a caller naming somebody else's
			// session and claiming `Stop` is handed that agent's digest and
			// spends its one wake: the victim's own Stop then delivers nothing.
			// SECURITY.md accepts the disclosure and used to claim the other
			// half was impossible, which was wrong.
			//
			// Moving the mark to the agent's own check_in was tried and is
			// worse. A notify wakes once by design, and an agent that reads its
			// wake and decides not to act never checks in, so the same FYI would
			// interrupt it every turn for the rest of its life. That rule has
			// its own test, and it is the right rule: this product exists to
			// stop agents being interrupted by each other.
			//
			// So the session id IS a capability on this path, and the document
			// now says so rather than promising an isolation that the design
			// cannot give. Found twice by the same review: the first fix stopped
			// the marking only on events that cannot deliver, which is what the
			// probe for it used, so the probe passed while a spoofed Stop still
			// worked.
			digest := e.mailDigest(l.ID, agentMail, announced, modelNotices)
			if err := e.recordHookFYIs(l, event, digest, fyis, now); err != nil {
				return core.Result{"error": err}
			}
			return e.deliverHookDigest(out, event, strict, l, digest,
				wake, announceKeys, noticeKeys, outcomeThrough, now)
		}
		return e.deferredHookOutput(l, event, stopActive, strict)
	})
}

func (e *Engine) deferredHookOutput(l *core.Agent, event string, stopActive, strict bool) core.Result {
	out := core.Result{}
	if cont := e.continuationReply(l, event, stopActive); cont != nil {
		out["decision"], out["reason"] = cont["decision"], cont["reason"]
	} else {
		// Informational output is omitted from a strict response by hookOutput.
		out["queued"] = "informational only: held for this agent's next activation " +
			"rather than extending a finished turn"
		out["agent"] = l.ID
		e.socketIdleEvent(l, event)
	}
	if event == "SessionStart" {
		return e.passiveHookOutput(l, event, strict)
	}
	return e.hookOutput(out, strict, event)
}

func (e *Engine) noteDeliveringHook(l *core.Agent, event string, now time.Time) {
	if isStopEvent(event) {
		delete(e.hookBoardTurns, l.ID)
		e.noteSocketBusy(l, now) // this Stop blocked; the turn continues
	}
}

func (e *Engine) deliverHookDigest(
	out core.Result, event string, strict bool, l *core.Agent, digest string,
	wake, announceKeys, noticeKeys []string,
	through map[uint64]uint64, now time.Time,
) core.Result {
	reminder := len(announceKeys) == 0 && len(noticeKeys) == 0 && e.allShownAtStop(wake)
	e.markWoken(wake, now)
	e.markShownAtStop(event, wake)
	e.markAnnounced(announceKeys, now)
	e.markNoticePresentation(noticeKeys, now)
	addDelivery(out, event, digest)
	if reminder {
		markStopReminder(out)
	}
	if err := e.consumeOutcomes(l.ID, through, now); err != nil {
		return core.Result{"error": err}
	}
	if err := e.consumePresentedContactNotices(l.ID, noticeKeys, now); err != nil {
		return core.Result{"error": err}
	}
	e.markInformationalNoticesDelivered(event, l.ID, noticeKeys)
	e.rememberRestartPresentation(l, wake, noticeKeys, announceKeys)
	e.noteDeliveringHook(l, event, now)
	return e.hookOutput(out, strict, event)
}

// AdoptSession attaches a harness session to an agent that has none.
//
// The wake path resolves an agent by the session id its harness quotes, so an
// agent carrying no session is unreachable by every lifecycle hook, forever,
// however correctly the plugin is installed. That is not a hypothetical: it is
// what an agent gets by registering outside its harness's MCP connection, and
// on the machine this was written on it left a maintainer's agent accumulating
// unread mail while nine consecutive wake polls resolved to nobody.
//
// Only when the agent has NONE. An agent that already has a session was bound
// by the path that knows best (its own registration), and overwriting that from
// an ambient header would let one bridge redirect another agent's wake path. So
// this heals the empty case and refuses to touch anything else.
func (e *Engine) AdoptSession(ctx context.Context, token, sessionID string, identity *core.AgentInfo) (bool, error) {
	if token == "" || sessionID == "" {
		return false, nil
	}
	// CHECK AND BIND AS ONE.
	//
	// These are two separate trips through the writer loop, so concurrent
	// callers all saw an empty SessionID and all bound: twenty ambient repairs
	// were each told they had adopted the agent, nineteen of them wrongly, and
	// the id that stuck was whichever finished last. Hook delivery then reaches
	// one session while every other holder believes it owns the mailbox, which
	// is the failure this repair exists to prevent, caused by the repair.
	//
	// The lock rather than a loop-side rule because binding is an OP: it goes
	// through the ledger, and an op cannot be issued from inside a query
	// without deadlocking the single writer. Serialising the pair is enough,
	// since the second caller's check then sees the first caller's bind.
	e.adoptMu.Lock()
	defer e.adoptMu.Unlock()
	// ONE TRIP. "Is it unbound?" and "bind it" were two trips through the
	// loop, and a check_in between them bound the real session, which this
	// then overwrote and ledgered. The fold answers both together.
	res, err := e.Do(ctx, &core.Op{
		Kind: core.OpBindSession, Token: token, SessionID: sessionID, BindIfUnbound: true, Agent: identity,
	})
	if err != nil {
		return false, err
	}
	bound, _ := res["bound"].(bool)
	return bound, nil
}

// BindSession attaches a harness session id to the caller's agent, so lifecycle
// hooks can find it later.
func (e *Engine) BindSession(ctx context.Context, token, sessionID string) (core.Result, error) {
	// Do, not query: this writes. It used to mutate the agent inside a read, which
	// meant no serial, no ledger record, and a binding that disappeared on the
	// next restart: silently disabling the wake path it exists to enable.
	return e.Do(ctx, &core.Op{
		Kind: core.OpBindSession, Token: token, SessionID: sessionID,
	})
}

// pendingMail lists what is waiting, and since [hooks] mail_bodies it quotes
// it rather than pointing at it.
//
// THIS WENT BOTH WAYS AND THE HISTORY IS THE POINT.
//
// It used to include 240 characters of the body. That was removed on a
// measured finding: hook_poll is authenticated by nothing. It takes a session
// id and a cwd off the wire, with no agent token, because a harness lifecycle
// hook does not have one, and that is the whole reason the endpoint exists. So
// any holder of the machine's coordination secret could call it with a peer's
// session id, or omit the session id and give the peer's working directory,
// and be handed that peer's private message text.
//
// The mechanism is real and still is. The THREAT was wrong. Every agent on a
// board is the same person's agent, holding the same secret, already able to
// call every tool on it. A confidentiality boundary between them is not
// protecting the operator from anyone; it is protecting the operator from
// themselves, at the price of the product. What it cost was measured too: an
// agent was woken to be told something had arrived and then spent check_in,
// read_mail and ack finding out what, with a harness warning preamble in front
// of it, when the text could have been in the first frame. A message service
// whose recipient must make three calls to read one message is a polling API
// with extra steps, which is the thing PHILOSOPHY rule 5 says this must not
// become.
//
// So the body travels. `[hooks] mail_bodies = false` restores the pointer, and
// the situation that calls for it is a machine whose accounts are not all
// yours. That is the only situation that calls for it.
//
// What still does NOT travel is anything the caller has to be trusted to
// receive: this quotes mail addressed to the agent the caller resolved to, and
// the resolution rule is AgentForHookOn's business, not this function's.
func (e *Engine) pendingMail(agent string, now time.Time) []string {
	return e.mailLines(agent, now, false)
}

// mailLines with quote=true carries the message text for the ONE
// surface that may carry it: the digest injected into the agent's own context.
//
// Split from pendingMail rather than switched inside it, because the guard
// that caught this merging explains why. The risk is not one agent reading
// another's mail, which is the same person's agent either way. It is that a
// HOST may attach hook output to the HUMAN's turn, and it has done, three
// times through three channels, each reported by an operator watching their
// own prompt box fill with mail addressed to an agent. So the human notice and
// the ambient waiting line stay counts-only and the split is structural: a
// future surface gets the quiet version unless it asks for the other one.
func (e *Engine) mailLines(agent string, now time.Time, quote bool) []string {
	return e.mailLinesFor(agent, now, quote, nil)
}

func (e *Engine) freshMailQuoted(agent string, now time.Time) []string {
	budget := mailQuoteBudget
	return e.freshMailQuotedBudget(agent, now, &budget)
}

func (e *Engine) freshMailQuotedBudget(agent string, now time.Time, budget *int) []string {
	lines, _ := e.freshMailPresentation(agent, now, budget)
	return lines
}

func (e *Engine) freshMailPresentation(agent string, now time.Time, budget *int) ([]string, []fyiPresentation) {
	keys := e.wakeKeys(agent, now)
	wanted := make(map[uint64]bool, len(keys))
	for _, key := range keys {
		_, serial, _ := strings.Cut(key, "\x00")
		n, _ := strconv.ParseUint(serial, 10, 64)
		wanted[n] = true
	}
	return e.mailPresentationForBudget(agent, now, wanted, budget)
}

func (e *Engine) mailLinesFor(agent string, now time.Time, quote bool, wanted map[uint64]bool) []string {
	budget := mailQuoteBudget
	if !quote {
		budget = 0
	}
	return e.mailLinesForBudget(agent, now, wanted, &budget)
}

func (e *Engine) mailLinesForBudget(agent string, now time.Time, wanted map[uint64]bool, budget *int) []string {
	lines, _ := e.mailPresentationForBudget(agent, now, wanted, budget)
	return lines
}

func (e *Engine) mailPresentationForBudget(
	agent string, now time.Time, wanted map[uint64]bool, budget *int,
) ([]string, []fyiPresentation) {
	var out []string
	var shown []fyiPresentation
	for _, m := range e.wakeOrderedMail(agent) {
		if len(out) == core.MaxMailboxPage {
			break
		}
		if wanted != nil && !wanted[m.Serial] {
			continue
		}
		if m.State != core.MsgStatePending && m.State != core.MsgStateDelivered {
			continue
		}
		line, complete := e.mailPresentationLine(m, now, budget)
		out = append(out, line)
		if m.Type == core.MsgNotify || m.Type == core.MsgHandoff {
			shown = append(shown, fyiPresentation{serial: m.Serial, full: complete})
		}
	}
	return out, shown
}

// Questions and requests remain owed after presentation. A complete bounded
// FYI presentation consumes it; shortened FYIs retain a read_mail pointer.
func (e *Engine) mailPresentationLine(m *core.Message, now time.Time, budget *int) (string, bool) {
	clears := fmt.Sprintf("ack(%d) closes it", m.Serial)
	if m.Expecting() {
		clears = fmt.Sprintf("respond(%d) closes it; the sender is waiting", m.Serial)
	} else if m.Type == core.MsgNotify {
		clears = ""
	}
	waited := ""
	if age := waitedFor(m.SentAt, now); age != "" {
		waited = ", waiting " + age
	}
	if session := e.visibleClaudeRelaySession(m); session != "" {
		// Presenting the whole notice consumes it, so the target goes with it.
		waited += ", claude_relay_session " + session
	}
	// The quote budget is shared across the complete digest, not per message.
	body, complete := e.quoteText(m.Serial, m.Body, budget)
	if body != "" {
		return fmt.Sprintf("#%d %s from %q%s: %s %s",
			m.Serial, m.Type, e.agentName(m.From), waited, body, clears), complete
	}
	return fmt.Sprintf("#%d %s from %q%s: read it with read_mail(%d), %s",
		m.Serial, m.Type, e.agentName(m.From), waited, m.Serial, clears), false
}

// Inbox remains ledger/serial ordered. A wake is a separate, bounded
// presentation: send priority decides which message gets the first attention
// and the first share of its quote budget within this one epoch.
func (e *Engine) wakeOrderedMail(agent string) []*core.Message {
	mail := e.state.Inbox(agent)
	sort.SliceStable(mail, func(i, j int) bool {
		if x, y := mail[i].PriorityRank(), mail[j].PriorityRank(); x != y {
			return x > y
		}
		return mail[i].Serial < mail[j].Serial
	})
	return mail
}

// mailQuoteBudget is how much message text one digest may carry, in runes,
// across every message in it. A digest rides in a hook's additionalContext and
// is read by a model at a turn boundary: it is worth real tokens on every
// activation, so it is bounded once for the whole thing rather than per
// message, and what does not fit keeps its read_mail pointer.
const mailQuoteBudget = 1600

// mailQuoteEach caps any single message, so one long one cannot eat the whole
// digest and leave nine others pointing at themselves.
const mailQuoteEach = 4000

// dueAnnouncements lists unacknowledged announcements that are due for another
// showing, WITHOUT recording that they were shown. markAnnounced does that.
//
// Throttled to AnnounceRetry. Without it the reminder rides EVERY hook the
// harness fires, for a busy agent, every turn, and an announcement repeated
// every turn is indistinguishable from a stuck loop. Repeating it is the point;
// repeating it constantly destroys the signal that makes it worth reading.
//
// THE BUDGET THIS STOPPED SPENDING. It recorded the send here, and HookPoll
// calls it long before deliverToModel decides whether this event may carry
// anything. UserPromptSubmit never spends freshness; Stop with stop_hook_active never
// delivers; WakeNone never delivers. Each of those still burned a retry, and
// five spaced-out non-delivering polls exhaust the budget, after which the
// sweep marks the announcement unacked and it drops out of the open-announcement
// pull path having never once been shown to the agent. The same split the wake
// path already needed, found in the same review, one function along.
func (e *Engine) dueAnnouncements(agent string, now time.Time) (out []string, keys []string) {
	for _, a := range e.state.Unacked(agent) {
		key := agent + "\x00" + strconv.FormatUint(a.Serial, 10)
		if last, ok := e.announceSent[key]; ok && now.Sub(last) < AnnounceRetry {
			continue
		}
		// Same rule as pendingMail: an unauthenticated caller learns THAT
		// something is owed, never what it says. An announcement is broadcast
		// to a space's members, not to whoever can name that agent's session id.
		// Names read_space rather than inbox. inbox returns announcements
		// alongside mail, but a host that renders the board panel may show that
		// structure to the human and not to the model: a reviewing agent hit
		// exactly this and could not reach the body it was being told to read.
		// read_space is unambiguous: one agent, its announcements, nothing else.
		keys = append(keys, key)
		out = append(out, fmt.Sprintf("#%d in agent %q from %q: read it with read_space(%q), "+
			"then acknowledge with ack_announcement(%d)", a.Serial, a.Space, a.From, a.Space, a.Serial))
	}
	return out, keys
}

// hookDigest writes what the model will actually read.
//
// THE STANDING FRAME IS NOT IN HERE, and that is the correction rather than an
// omission. Peer mail is data the agent may act on or decline, never an
// instruction, and for two releases every digest said so in its own header,
// along with a reminder to answer using its own token. Both are true, neither
// changes between one message and the next, and an agent receiving its
// fortieth wake of the day has read them thirty-nine times: a sentence that
// cannot vary carries no information, and repeating it in the body spends the
// agent's attention on the frame instead of on the message. It belongs where a
// standing fact belongs, which is the orientation payload an agent reads once,
// so it now lives in the register result (internal/mcp/frame.go) and in
// dibs://skills. What goes in the body is what changed since the last one.
//
// The framing itself is not optional and did not move because it stopped
// mattering. A coordination service that phrases peer messages as commands is
// an orchestrator wearing a service's hat; the question was only where to say
// it once rather than where to say it always.
func hookDigest(agent string, mail, announced, notices []string) string {
	return hookDigestCounts(agent, mail, announced, notices, len(notices))
}

func (e *Engine) mailDigest(agent string, mail, announced, notices []string) string {
	return hookDigestCounts(e.agentName(agent), mail, announced, notices, e.outstandingUpdateCount(agent))
}

func hookDigestCounts(agent string, mail, announced, notices []string, updates int) string {
	var b strings.Builder
	b.WriteString("Dibs: ")
	if len(notices) > 0 {
		fmt.Fprintf(&b, "%d outstanding update units ", updates)
	}
	if len(notices) > 0 && (len(mail) > 0 || len(announced) > 0) {
		b.WriteString("and ")
	}
	if len(mail) > 0 {
		fmt.Fprintf(&b, "%d mail item(s) ", len(mail))
	}
	if len(mail) > 0 && len(announced) > 0 {
		b.WriteString("and ")
	}
	if len(announced) > 0 {
		fmt.Fprintf(&b, "%d unacknowledged announcement(s) ", len(announced))
	}
	fmt.Fprintf(&b, "for your agent %q.\n", agent)
	for _, line := range notices {
		// Something happened TO this agent that it did not do and could not have
		// inferred: admitted, promoted, evicted. First, because it changes what
		// the agent may do next.
		b.WriteString("  AGENT: " + line + "\n")
	}
	for _, line := range mail {
		b.WriteString("  " + line + "\n")
	}
	for _, line := range announced {
		// Named as requiring an ack, with the tool that clears it. An
		// announcement the model reads but does not acknowledge keeps coming
		// back, which reads as a broken loop unless the way out is stated in
		// the same breath.
		b.WriteString("  ANNOUNCEMENT (acknowledge with ack_announcement) " + line + "\n")
	}
	return b.String()
}

// waiting summarises what this agent has not dealt with, in one line, or "".
//
// This is the delivery path of last resort, and on most harnesses it is the
// only one. A lifecycle hook can push mail into a session, but only two
// harnesses have hooks, only if the plugin is installed, only if it was loaded
// before the session started, and only if the agent registered with the session
// id the hook will quote. Every one of those is a real way to end up with an
// agent that is told mail arrives by itself and never sees any: measured on
// this machine, on an agent that had registered without a session id, whose
// mail sat unread while `dibs doctor` reported hooks resolving perfectly.
//
// A tool RESULT is the one channel that always exists. The agent is already
// paying for it, it needs no configuration, no plugin and no hook, and it
// cannot be misrouted, because it goes back down the connection the caller
// authenticated on. So every write an agent makes is a chance to say that
// something is waiting, and it costs nothing on the overwhelmingly common path
// where nothing is.
//
// Counts and corrective read calls, never content: the same rule pendingMail
// follows. The reads are authenticated and return the real thing; a shortened
// inbox update names its full parent read so the agent can actually clear it.
func (e *Engine) waiting(agent string, now time.Time) string {
	// ONE walk of the inbox, for both the count and the age.
	//
	// Inbox() scans every message on the board, allocates, and sorts. This
	// function rides on every authenticated write, which is what makes it the
	// most reliable delivery path here and also what makes a second scan
	// expensive: splitting the age out into its own helper had it calling
	// Inbox() again, doubling the cost of the hottest path in the daemon to
	// re-derive something the first walk already had in hand.
	mail, oldestMail := e.unreadAndOldest(agent)
	// Deliberately NOT dueAnnouncements: that one RECORDS having shown the
	// reminder, and throttles on that record. Calling it here would burn the
	// hook path's retry budget on a line the agent may not be reading for
	// announcements at all, and the two would then take turns going silent.
	unacked := e.state.Unacked(agent)
	announced, notices := len(unacked), e.outstandingUpdateCount(agent)
	// Work the agent OWES is not news, so it is not in this line. It rode on
	// every authenticated write, and in the 2026-10-18 fleet survey five
	// agents named the same "35 owed requests ... oldest waiting 13 days" as
	// the noise that buried their real mail: parked, approved lanes they could
	// not close yet and had not forgotten. It is still everywhere it belongs:
	// check_in and inbox list owed_work with each completion call, the board
	// row carries owes, and an owed request counts as declared work, so a turn
	// Dibs started is still continued over it at Stop.
	if mail == 0 && announced == 0 && notices == 0 {
		return ""
	}
	line := e.mailboxNewsText(agent)
	if extra := waitingCounts(0, announced, notices); extra != "" {
		if line != "" {
			line += ", "
		}
		line += extra
	}
	line += ": " + waitingReadHint(mail, announced, e.takeNotices(agent))
	if age := waitedFor(e.oldestWaiting(oldestMail, agent, unacked), now); age != "" {
		line += " The oldest has been waiting " + age + "."
	}
	return line
}

// Point at the full envelope for outcomes and reviews: inbox may only quote a
// shortened body and cannot then durably mark it read. Generic news, ordinary
// mail and announcements still use inbox. Parent ids are bounded by the shown
// notice view, deduplicated and ordered by their first outstanding event.
func waitingReadHint(mail, announced int, notices []notice) string {
	inbox := mail > 0 || announced > 0
	contact, standalone := false, false
	at := map[uint64]int{}
	var parents []string
	for _, n := range notices {
		if !n.ReadParent || n.Msg == 0 {
			contact = contact || durableContactNotice(n.Kind)
			standalone = true
			inbox = true
			continue
		}
		i, seen := at[n.Msg]
		if !seen {
			i = len(parents)
			at[n.Msg] = i
			parents = append(parents, "#"+strconv.FormatUint(n.Msg, 10))
		}
		// A verdict is the answer its sender stopped for, so the pointer
		// says which: "updates on #265039" alone read as bookkeeping and a
		// finished deliverable went unnoticed for seventy minutes
		// (agenxy-design, 2026-10-22).
		if word := verdictWord[n.Kind]; word != "" {
			parents[i] = "#" + strconv.FormatUint(n.Msg, 10) + " (" + word + ")"
		}
	}
	var reads []string
	if contact {
		reads = append(reads, "call inbox for contact alerts, mail, announcements and other updates")
	} else if inbox {
		reads = append(reads, "call inbox for mail, announcements and other updates")
	}
	if standalone {
		// inbox shows these and consumes nothing; only the agent's own
		// check_in clears them. Naming inbox alone sent an agent round the
		// loop: it followed the hint, the update stayed, and every Stop
		// repeated it (dibs-architect, 2026-12-06).
		reads = append(reads, "updates with no message number clear at your next check_in")
	}
	if len(parents) > 0 {
		// The cheap call first: ack reads the update units durably without
		// returning the envelope, which read_mail repeats in full (one
		// agent paid about 10k tokens per clear; 2026-10-21 survey).
		reads = append(reads, "updates on "+strings.Join(parents, ", ")+
			": use those message numbers with ack(N) to clear without bodies or read_mail(N) to read and clear")
	}
	return strings.Join(reads, "; ") + "."
}

// verdictWord names each answer to a sender's own message, in the case the
// Stop hook uses for it.
var verdictWord = map[string]string{
	"message.done": "DONE", "message.answered": "answered", "message.approved": "APPROVED",
	"message.denied": "DENIED", "message.declined": "declined", "message.queued": "queued",
}

// verdictLines are the answers among an agent's outstanding updates, worded
// as the Stop hook words them, with a finished request's deliverable: the
// line the agent needs in order to act, where a count would read as noise.
// Bounded, because this rides on every prompt.
func (e *Engine) verdictLines(notices []notice) []string {
	const most = 4
	var lines []string
	for _, n := range notices {
		if verdictWord[n.Kind] == "" || n.Text == "" {
			continue
		}
		line := n.Text
		if n.ReadParent && n.Kind == "message.done" {
			if m := e.state.Messages[n.Msg]; m != nil && m.Deliverable != "" {
				line += ": delivered at " + boundedDeliverable(m.Deliverable)
			}
		}
		if len(lines) == most {
			lines = append(lines, "more answers are listed by read_mail on each request")
			break
		}
		lines = append(lines, line)
	}
	return lines
}

// boundedDeliverable is the worker's own words, one line and at most 200
// bytes of valid UTF-8.
func boundedDeliverable(value string) string {
	value = strings.Join(strings.Fields(value), " ")
	n := min(len(value), 200)
	for n > 0 && !utf8.ValidString(value[:n]) {
		n--
	}
	if n < len(value) {
		return value[:n] + "..."
	}
	return value
}

// unreadAndOldest counts what is unread and when the earliest of it was sent,
// in one pass, because the caller needs both and the walk is not cheap.
func (e *Engine) unreadAndOldest(agent string) (int, time.Time) {
	var n int
	var oldest time.Time
	for _, m := range e.state.Inbox(agent) {
		if m.State != core.MsgStatePending && m.State != core.MsgStateDelivered {
			continue
		}
		// An FYI a wake already ANNOUNCED has had its reminder (FYIs are read
		// once, never nagged). Counting it here appended "43 announced FYIs
		// awaiting presentation" to every send, declare and respond reply
		// (agenxy-dev-0, gpt-agenxy-dev-1, 2026-10-21 survey). check_in and
		// inbox still list them, first among seen mail.
		if m.Type == core.MsgNotify && m.NotifyAnnouncedAt >= max(m.AdoptedAt, 1) {
			continue
		}
		n++
		if !m.SentAt.IsZero() && (oldest.IsZero() || m.SentAt.Before(oldest)) {
			oldest = m.SentAt
		}
	}
	return n, oldest
}

// waitingCounts is the "2 unread message(s), 1 update(s) to you" half.
func waitingCounts(mail, announced, notices int) string {
	var parts []string
	if mail > 0 {
		parts = append(parts, fmt.Sprintf("%d unread message(s)", mail))
	}
	if announced > 0 {
		parts = append(parts, fmt.Sprintf("%d unacknowledged announcement(s)", announced))
	}
	if notices > 0 {
		parts = append(parts, fmt.Sprintf("%d update(s) to you", notices))
	}
	return strings.Join(parts, ", ")
}

// oldestWaiting is when the earliest thing this line reports actually arrived,
// across ALL of the kinds it reports rather than just the mail.
//
// It used to be folded into waiting and read the inbox alone, so an
// announcement-only or update-only nudge printed the same bytes on call one and
// on call four hundred: exactly the habituation the age was added to cure, left
// alive on two of the three sources. The line does not announce unread MAIL, it
// announces what is waiting, so the age has to be the age of the oldest of
// those, whichever kind it turns out to be.
//
// Found by a pre-release review that read the fix instead of the claim: the
// changelog said both surfaces now carry the age of what is waiting, and the
// code carried the age of one source in three.
//
// Takes the mail time and `unacked` rather than fetching either, because the
// caller has already walked both and neither walk is cheap: Inbox scans every
// message on the board and sorts, Unacked scans every announcement. Fetching
// them here read better and made the line that rides on EVERY authenticated
// write do all of that twice.
func (e *Engine) oldestWaiting(
	fromMail time.Time, agent string, unacked []*core.Announcement,
) time.Time {
	oldest := fromMail
	older := func(t time.Time) {
		if !t.IsZero() && (oldest.IsZero() || t.Before(oldest)) {
			oldest = t
		}
	}
	for _, a := range unacked {
		older(a.MadeAt)
	}
	older(e.oldestNotice(agent))
	return oldest
}

// waitedFor renders how long the oldest unread thing has sat, or "" if it has
// not sat long enough to be worth saying.
//
// THIS IS THE ESCALATION, and it is the whole point of the line.
//
// The nudge above is delivered on every authenticated write, which makes it the
// most reliable channel in the product: no hook, no plugin, no session id, and
// it cannot be misrouted. It worked perfectly and an agent ignored it anyway,
// forty times in one session, because it said exactly the same words on call 40
// as on call 1. A sentence that never changes stops being read: the eye learns
// its shape and skips it, which is habituation and not disobedience. The
// project already knew this about the OTHER channel and wrote it down: "an
// unread notify never escalates, the digest line is identical at one unread and
// at twenty, so an agent in a loop habituates within a few turns".
//
// An age fixes it without shouting, and does it two ways at once. It is a FACT
// the agent can weigh, which a repeated imperative is not: five minutes and two
// hours call for different responses and the old line could not tell them
// apart. And it is different text every time, so there is no fixed shape to
// learn.
//
// Under the floor it says nothing. Mail that has been waiting ninety seconds is
// not a problem, and an age on it would spend the novelty of a changing
// sentence on the case that does not need one, which is how this line went
// blind in the first place.
func waitedFor(oldest, now time.Time) string {
	if oldest.IsZero() {
		return ""
	}
	d := now.Sub(oldest)
	switch {
	case d < WaitingAgeFloor:
		return ""
	case d < time.Hour:
		return strconv.Itoa(int(d.Minutes())) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d.Hours())) + "h" + strconv.Itoa(int(d.Minutes())%60) + "m"
	}
	return strconv.Itoa(int(d.Hours()/24)) + "d"
}

// WaitingAgeFloor is how long unread mail sits before the nudge starts saying
// so. Short enough that a working agent sees it inside one task, long enough
// that freshly-arrived mail does not spend the signal.
const WaitingAgeFloor = 5 * time.Minute

// addDelivery writes the digest into the shape a harness reads, and asks for
// the continuation that makes it readable.
//
// Split out of HookPollFrom to keep that dispatch inside its complexity
// budget, and because the two halves are one decision: what the agent is told,
// and the field without which it is told nothing.
func addDelivery(out core.Result, event, digest string) {
	digest = strings.TrimRight(digest, "\n")
	if isStopEvent(event) {
		// Claude Code delivers reason to the model when decision is block,
		// for both Stop and SubagentStop. additionalContext is a separate
		// feedback carrier: sending the digest there too repeats the mail.
		// Contract re-read 2026-10-29:
		// https://code.claude.com/docs/en/hooks#stop-decision-control
		// This is also Codex's Stop carrier; codexHookKeys still filters the
		// output at the edge. Keep the explanatory lead for Claude's error label.
		out["decision"] = "block"
		out["reason"] = stopReasonLead + digest
		return
	}
	out["hookSpecificOutput"] = map[string]any{
		"hookEventName": event, "additionalContext": digest,
	}
}

// stopReasonLead opens a blocking Stop's reason, which the harness labels an
// error. Mail is not one.
const stopReasonLead = "Not an error, new Dibs mail. "

// isStopEvent reports the two events that END a turn, and so are the only
// ones where continuing has to be asked for explicitly.
func isStopEvent(event string) bool {
	return event == "Stop" || event == "SubagentStop"
}

// deliverToModel decides whether this news is worth extending a turn for.
//
// On Stop, a delivery genuinely continues the turn: it is sent as
// `decision: "block"` with a reason, which is the documented way to keep a
// conversation going, and the same loop protections apply. Every message an
// agent or human wrote to this recipient deserves that delivery, a plain FYI
// included. Generated updates alone do not buy another model turn.
//
// Dibs already knows how urgent a thing is, because the sender said so when
// they chose a type. A question or a request has somebody blocked on the
// answer. A handoff is work its sender has stopped doing, so the only thing
// between it and nobody doing it is this agent noticing. An unacknowledged
// announcement carries collision risk by definition. Typed grant/adoption
// verdicts and flagged reviews need a decision too. Generated progress, queue
// updates, ordinary approvals and accepted reviews wait for the next natural
// activation or ride an actionable digest.
//
// SessionStart carries fresh information at a natural activation.
// UserPromptSubmit is handled above with a passive pointer: it never spends
// wake freshness or starts a turn. This dispatcher handles fresh delivery.
func (e *Engine) deliverToModel(event string, fresh, blocked, stopActive bool) bool {
	switch event {
	case "UserPromptSubmit":
		// Passive backlog recovery is separate from wake delivery.
		return false
	case "Stop", "SubagentStop":
		// Never twice in a row, and FRESHNESS is what guarantees that.
		//
		// `stopActive` was the guard, on the reading that stop_hook_active
		// means "this turn is already running because a stop hook continued
		// it". Claude Code's documentation now defines it as "true when at
		// least one Stop or SubagentStop hook is configured for this event",
		// which is ALWAYS true wherever Dibs is installed, because Dibs
		// configures one. Wiring that field through would therefore switch
		// every Stop delivery off permanently, and it reads like an obvious
		// improvement, which is exactly why this says so here. The plugin does
		// not send it today.
		//
		// The real loop guard is `fresh`: markWoken records each message as
		// announced to this agent, so the same mail cannot continue a turn
		// twice however many Stop hooks fire. It is kept as a hard condition
		// rather than a policy for that reason.
		if stopActive || e.WakePolicy() == WakeNone || !fresh {
			return false
		}
		// Both enabled policies require the typed actionable cause selected
		// by hookDeliveryCauses; an informational update alone never continues.
		return e.WakePolicy() == WakeAll || blocked
	default:
		return fresh
	}
}

// Continuing a finished turn costs a model turn. Stop shares the native
// socket's typed cause, rather than any unread digest line. Informational
// units remain unconsumed until delivery actually reaches model context.
func (e *Engine) hookDeliveryCauses(
	l *core.Agent, event string, now time.Time, fresh, blocked bool,
) (bool, bool) {
	if isStopEvent(event) {
		actionable := e.actionableSocketMail(l, now, true)
		return actionable, actionable
	}
	return fresh, blocked
}

// WakePhase is which news may extend a turn.
type WakePhase string

const (
	// WakeAll is the default route policy. Stop and sockets additionally
	// require the shared typed actionable cause; generated updates wait
	// for a natural activation or rides an actual delivering digest.
	WakeAll WakePhase = "all"
	// WakeUrgent restricts the wake to work somebody is blocked on: questions,
	// requests, handoffs, unacknowledged announcements, changes to the agent's
	// own standing. For an operator who would rather an FYI never cost a turn.
	WakeUrgent WakePhase = "urgent"
	// WakeNone never extends a turn. For an operator who wants Dibs to be
	// strictly pull-shaped, with passive natural-boundary pointers and the
	// authenticated `waiting` line as the only signals.
	WakeNone WakePhase = "none"
)

// WakePolicy reports which news is allowed to extend a turn.
func (e *Engine) WakePolicy() WakePhase {
	e.wake.mu.RLock()
	defer e.wake.mu.RUnlock()
	if e.wake.policy == "" {
		return WakeAll
	}
	return e.wake.policy
}

// SetWakePolicy applies the operator's `[wake] extend_turn_for` setting.
func (e *Engine) SetWakePolicy(p WakePhase) {
	e.wake.mu.Lock()
	defer e.wake.mu.Unlock()
	e.wake.policy = p
}

// SetNoticesWake applies `[wake] notices_wake`: whether situational awareness
// alone may extend a turn. Off by default; see WakeConfig for the cost argument.
func (e *Engine) SetNoticesWake(on bool) {
	e.wake.mu.Lock()
	defer e.wake.mu.Unlock()
	e.wake.noticesOff = !on
}

// SetMailBodies applies `[hooks] mail_bodies`: whether a hook delivery
// carries the message text or a pointer to it. On by default; see
// boardconfig.HooksConfig for why it was off for a while and why that was the
// wrong trade for a board whose agents all belong to one person.
func (e *Engine) SetMailBodies(on bool) {
	e.wake.mu.Lock()
	defer e.wake.mu.Unlock()
	e.wake.bodiesOff = !on
}

func (e *Engine) mailBodies() bool {
	e.wake.mu.RLock()
	defer e.wake.mu.RUnlock()
	return !e.wake.bodiesOff
}

// SetSocketWakes is [wake] sockets: off, and the daemon's peer-socket route
// neither counts as reachability nor runs.
func (e *Engine) SetSocketWakes(on bool) {
	e.wake.mu.Lock()
	defer e.wake.mu.Unlock()
	e.wake.socketsOff = !on
}

func (e *Engine) socketWakesOn() bool {
	e.wake.mu.Lock()
	defer e.wake.mu.Unlock()
	return !e.wake.socketsOff
}

// noticesWake reports the setting.
func (e *Engine) noticesWake() bool {
	e.wake.mu.Lock()
	defer e.wake.mu.Unlock()
	return !e.wake.noticesOff
}

// situationalCount applies `[wake] notices_wake` to a notice count.
//
// Extracted so HookPoll stays under the complexity limit, and because the
// setting reads better named than as a bare `if` in the middle of the wake
// computation: it governs situational awareness ONLY, and never a notice
// somebody is waiting on. See notice.Blocking.
func (e *Engine) situationalCount(n int) int {
	if !e.noticesWake() {
		return 0
	}
	return n
}

// somebodyIsWaiting reports whether any unread message expects a response.
func (e *Engine) somebodyIsWaiting(agent string) bool {
	for _, m := range e.state.Inbox(agent) {
		if m.State != core.MsgStatePending && m.State != core.MsgStateDelivered {
			continue
		}
		if m.Expecting() || m.Type == core.MsgHandoff {
			return true
		}
	}
	return false
}

// wakeState holds the operator's wake policy.
type wakeState struct {
	mu     sync.RWMutex
	policy WakePhase
	// noticesOff inverts the setting so the ZERO VALUE is the documented
	// behaviour. A plain `notices bool` would make an engine nobody configured
	// silently quieter than the specification says, which is exactly the trap
	// this field is shaped to avoid.
	noticesOff bool
	// bodiesOff inverts [hooks] mail_bodies for the same reason noticesOff
	// inverts its setting: the zero value has to be the documented behaviour,
	// and the documented behaviour is that a delivery carries the mail.
	bodiesOff bool
	// socketsOff inverts [wake] sockets the same way.
	socketsOff bool
}

// freshForWake reports whether this agent has unread mail it has not already
// been woken for, and records the wake.
//
// The wake fires on arrival, which is what makes a fleet independent of anyone
// being at a keyboard. It fires ONCE per message, which is what stops it
// nagging: an agent that read something and chose not to act has exercised the
// judgement the digest explicitly grants it, and re-waking it every turn would
// be taking that back.
//
// Work somebody is BLOCKED on is the exception, and comes back on the same
// retry an unacknowledged announcement uses. A question with nobody answering
// is not a decision, it is a peer waiting, and the whole point of a deadline is
// that somebody notices before it expires.
func (e *Engine) freshForWake(agent string, now time.Time) bool {
	keys := e.wakeKeys(agent, now)
	e.markWoken(keys, now)
	return len(keys) > 0
}

// wakeKeys reports which messages would be announced to this agent now, WITHOUT
// recording that they were. markWoken does that, and only once the wake has
// actually been handed to a model.
//
// THE BUG THE SPLIT FIXES. This was one function, and HookPoll called it to
// compute `fresh` BEFORE deliverToModel decided whether this event may deliver
// at all. UserPromptSubmit now carries a passive recovery pointer but still
// must not spend a wake. Freshness was already spent before that decision, so
// the Stop that followed found nothing fresh and the agent was never woken.
// Typing consumed the wake that typing is specifically not allowed to carry.
//
// Worse because hook_poll takes no token, deliberately: any caller naming a
// victim's session id could spend that agent's wake without ever reading a word
// of its mail. SECURITY.md is explicit that the token-less path must not
// consume or advance anything, and this was the one thing it advanced.
func (e *Engine) wakeKeys(agent string, now time.Time) []string {
	var keys []string
	live := map[string]bool{}
	for _, m := range e.wakeOrderedMail(agent) {
		if m.State != core.MsgStatePending && m.State != core.MsgStateDelivered {
			continue
		}
		key := agent + "\x00" + strconv.FormatUint(m.Serial, 10)
		live[key] = true
		if e.notifyPresented(agent, m) {
			continue // raw delivered FYIs stay readable, without buying another turn
		}
		last, seen := e.wokeFor[key]
		switch {
		case !seen:
			// Never announced to this agent: this is the arrival.
		case m.Expecting() && now.Sub(last) >= stopReminderAfter(e.stopShown[key]):
			// Somebody is still blocked, and the deadline is still running.
		default:
			continue
		}
		keys = append(keys, key)
	}
	// Bounded by what is actually unread: a mailbox that empties takes its
	// throttle entries with it, so this cannot grow with the ledger. Pruning is
	// not consumption, so it stays here on the read side.
	for key := range e.wokeFor {
		if !live[key] && strings.HasPrefix(key, agent+"\x00") {
			delete(e.wokeFor, key)
			delete(e.stopShown, key)
		}
	}
	return keys
}

// markWoken records that these messages were announced.
//
// Called only where a wake was really delivered. See the note at the call site
// for why that is on the token-less path, and what it costs.
func (e *Engine) markWoken(keys []string, now time.Time) {
	for _, k := range keys {
		e.wokeFor[k] = now
	}
}

// logHookResolution records WHICH agent a hook resolved to, and says so loudly
// when it resolved to nobody in a directory that has agents.
//
// The wake path fails silently by construction: hook_poll answers, the agent it
// answered for is simply not the one asking, and nothing anywhere says so. A
// whole night went into diagnosing exactly that on this board, with three
// agents producing three different and mostly wrong accounts of it, because the
// only observable was "my mail never arrives". The daemon knew the answer on
// every single call and never wrote it down.
//
// The id is logged because it is the thing that differs. A Claude Code session
// carries several (its session UUID, a host session id, and the `host-<ppid>`
// the stdio bridge derives), the hook sends one and register may have bound
// another, and only a coincidence makes them match. Seeing the arriving id
// beside the resolved agent is the whole diagnosis.
//
// Operator-only, in the daemon's own log, which already redacts tokens, nonces
// and message bodies. No mail, no counts, nothing about what is waiting.
//
// The existing non-Codex unresolved case is INFO only when this directory has agents. A
// session in a directory nobody has ever coordinated from resolving to nobody
// is the ordinary case and would drown the signal; a session in a directory
// that HAS agents, resolving to none of them, is the fault.
func (e *Engine) logHookResolution(sessionID, cwd, event, host string, l *core.Agent, strict, finishingRecorded bool) {
	// The shipped Codex hooks set strict_output. Observe their arrivals even
	// when the session lookup fails, without inferring a binding from cwd.
	if l != nil && wakeHarness(l) == "codex" || l == nil && strict {
		e.logCodexHookReceipt(sessionID, event, host, l, finishingRecorded)
		return
	}
	if sessionID == "" {
		return
	}
	if l != nil {
		slog.Debug("hook resolved",
			"session_id", sessionID, "agent", l.ID, "event", event, "cwd", cwd)
		return
	}
	if !e.state.AgentsOn(cwd, host) {
		slog.Debug("hook resolved to nobody, and this directory has no agents",
			"session_id", sessionID, "event", event, "cwd", cwd)
		return
	}
	// Same discriminator as the counters: a miss beside agents whose own
	// hooks all resolve is a session that never registered, not a fault.
	if e.hookStranger(cwd, host) {
		slog.Debug("hook resolved to nobody: an unregistered session beside reachable agents",
			"session_id", sessionID, "event", event, "cwd", cwd)
		return
	}
	slog.Info("hook resolved to NOBODY in a directory that has agents: "+
		"the wake path is reaching no one for this session",
		"session_id", sessionID, "event", event, "cwd", cwd)
}

// The daemon's log timestamp records arrival. Attribute only what the hook
// path recorded, and omit mail, arguments other than lifecycle metadata, and cwd.
func (e *Engine) logCodexHookReceipt(sessionID, event, host string, l *core.Agent, finishingRecorded bool) {
	limit := e.state.Limits.MaxIDBytes
	attrs := []slog.Attr{
		slog.String("session_id", trimRunes(sessionID, limit)),
		slog.String("event", trimRunes(event, limit)),
		slog.String("host", trimRunes(host, limit)),
	}
	attribution := "unmatched_session"
	if l != nil {
		attrs = append(attrs, slog.String("agent", l.ID), slog.String("binding_session_id", wakeSessionOf(l)))
		switch {
		case finishingRecorded:
			attribution = "recorded"
		case !l.SessionIsCurrent(sessionID):
			attribution = "previous_session"
		default:
			attribution = "not_finishing_event"
		}
	}
	slog.LogAttrs(context.Background(), slog.LevelInfo, "Codex hook receipt",
		append(attrs, slog.String("attribution", attribution))...)
}

// reattachHint tells an unresolved session that an agent of its own may be
// waiting to be reclaimed, without telling it anything about that agent's mail.
//
// Deliberately thin. It names agents that were working in THIS directory and
// are not currently live, and says how to become one again. It does not say
// whether they have mail, how much, or from whom: this session has not proved
// it is any of them, and the whole reason the directory fallback is refused
// elsewhere is that an earlier build answered a stranger with another agent's
// private messages.
//
// Empty when there is nothing useful to say, which is the common case: a
// session in a directory nobody has ever coordinated from should see nothing at
// all, and a hook that speaks on every turn is one people disable.
//
// That last clause was written here before the code under it did the opposite,
// and the prediction came true exactly as stated. This was a pure function of
// (session, cwd) and state, with no memory of having spoken; the Claude Code
// plugin installs hook_poll on SessionStart, UserPromptSubmit, Stop AND
// SubagentStop, so an unregistered session in a directory holding idle agents
// was told to reattach before every prompt it answered, forever.
//
// An operator reported it from the other end, and their agent had already
// reasoned out the trap: it could not turn this off. Unregistering makes it
// fire MORE, since "not registered" is the trigger condition, and the only
// switch is the plugin's global one, which would take Dibs away from every
// other session on the machine. A hint you cannot decline, repeated on every
// turn, is coercive whatever it says, and rule 4 is that this service is
// advisory.
//
// So: once per session, and that is the whole budget. This is a POINTER, and a
// pointer that did not land the first time does not land the tenth. An agent
// that read it and chose not to reattach has DECIDED, and asking again is
// nagging a decision that was already Dibs's to accept.
func (e *Engine) reattachHint(sessionID, cwd, host string, now time.Time) string {
	if sessionID == "" || cwd == "" {
		return "" // the directory fallback already handles this case
	}
	// Pruned here rather than in sweep because this is the only path that
	// writes it, and an unresolved session is in no live set to prune against:
	// not being in state is what makes it unresolved. Time is the only bound
	// available, so it is the one used.
	for id, when := range e.hinted {
		if now.Sub(when) > hintMemory {
			delete(e.hinted, id)
		}
	}
	if _, said := e.hinted[sessionID]; said {
		return ""
	}
	names := e.state.ReattachableOn(cwd, host)
	if len(names) == 0 {
		return "" // nothing to point at, so nothing is spent
	}
	if len(names) > 3 {
		names = names[:3]
	}
	e.hinted[sessionID] = now
	e.saveHints()
	// Grammar, because this is prose a person reads over their agent's
	// shoulder: a list of three that "is idle now" reads as a machine talking.
	were, mine, theirs := "is", "If that is you", "If it is not"
	if len(names) > 1 {
		were, mine, theirs = "are", "If one of those is you", "If none of them is you"
	}
	return "Dibs: this session is not registered, and " + strings.Join(names, ", ") +
		" worked in this directory before and " + were + " idle now. " + mine +
		" returning, register with the SAME name and the nonce you kept: you reattach " +
		"to it, and anything waiting for it becomes visible to you. Registering under " +
		"a new name instead makes a sibling that cannot read its predecessor's mail. " +
		theirs + ", register as yourself and ignore this: you will not be asked again today."
}

// hintMemory is how long a spent reattach pointer is remembered.
//
// Not a retry interval: nothing re-fires at the end of it. It exists only so a
// map keyed by session id cannot grow for the life of the daemon, and it is a
// day because a session still running a day later is a new working day, and
// being told once more is the cheapest possible way to be wrong about it.
//
// The hint's closing promise says "again today" and not "again" for exactly
// this reason. A promise this constant does not keep would be a lie in the one
// sentence whose whole job is to stop the reader worrying about the next one.
const hintMemory = 24 * time.Hour

// hookEvent defaults the event name, which some harnesses omit.
func hookEvent(event string) string {
	if event == "" {
		return "SessionStart"
	}
	return event
}

// unresolvedSession answers a hook whose session matched no agent: the reattach
// pointer when there is one, and silence otherwise.
//
// Split out because HookPoll is the busiest function in this file and this is a
// separate decision with its own reasoning, not a step in answering a resolved
// session.
func unresolvedSession(hint, event string) core.Result {
	if hint == "" {
		return core.Result{} // empty result ⇒ nothing injected
	}
	return core.Result{"hookSpecificOutput": map[string]any{
		"hookEventName": hookEvent(event), "additionalContext": hint,
	}}
}

// markAnnounced records that these announcements were shown, and spends one
// retry each. Called only where a digest was really delivered.
func (e *Engine) markAnnounced(keys []string, now time.Time) {
	for _, k := range keys {
		e.announceSent[k] = now
		e.announceTries[k]++
	}
}
