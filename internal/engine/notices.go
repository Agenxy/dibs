// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// Things that happen TO an agent, which it would otherwise never hear about.
//
// An agent that declares work under a director gate is told
// `action: "awaiting_director"` and then, until this existed, nothing: ever.
// It was admitted seconds later and had no way to know short of polling the
// event stream on the off-chance. Same for an agent queued behind an exclusive
// agent's owner: promoted when the owner left, and never told. Same for one a
// director evicted: still believes it holds the agent.
//
// All three are state changes the agent did not initiate and cannot predict,
// and all three were silent. That is the same class of bug as a declaration
// that matched nothing without saying why, and it deserves the same fix: the
// agent is TOLD, through the wake path it already has.
//
// Generic notices are EPHEMERAL, like announceSent. Outcomes and reviews are
// state-derived bounded views with independent ledgered read prefixes; losing
// the cache cannot lose them or repeat a fully delivered body. Generic notices
// are REBUILT on
// restart: verdicts from state (rebuildBlockingNotices) and everything
// situational from the replayed event ring (rebuildSituationalNotices), each
// gated on the agent's awareness watermark. The cost of a restart is at most
// one repeated notice about something that genuinely happened, and never a
// lost one: "you were evicted" is an instruction, and an instruction that
// vanishes with the daemon leaves the agent carrying on. Issue #75.
// maxNotices bounds what one agent can accumulate without polling. The newest
// matter most: being told you were admitted an hour ago and then evicted is
// worse than being told only the eviction.
const maxNotices = 16

type notice struct {
	// The canonical event kind, including on rebuild. DONE eligibility depends
	// on current declarations; it cannot be inferred from rendered text or the
	// message's later state (a flag can arrive after DONE).
	Kind string
	// Serial is the EVENT that produced this notice, used for ordering.
	Serial uint64
	// Msg is the MESSAGE the notice points at, when it points at one, so that
	// reading that message satisfies the instruction the notice gave.
	//
	// Distinct from Serial deliberately, and the distinction is the bug this
	// field exists for: a notice saying "read_mail(746)" is produced by the
	// respond event at serial 749. Clearing by the event serial never matches
	// what the agent was told to read, so the notice survived being obeyed and
	// the wake path repeated it every turn.
	Msg  uint64
	Text string
	// WakeBehind groups the sender's messages waiting on the same app turn.
	WakeBehind    time.Time
	WakeRecipient string
	WakeBinding   nativeContactFence
	// ReadParent marks an envelope outcome/review whose full read_mail clears
	// its durable unread prefix. A trimmed inbox rendering deliberately cannot.
	ReadParent bool
	// At is when the thing being reported HAPPENED, not when this notice was
	// queued, and the difference is the whole reason it is a parameter rather
	// than a time.Now() in pushNoticeAs.
	//
	// The notice cache is derived and is rebuilt from the event stream on
	// restart. Stamped at push time, every notice an agent had been ignoring
	// for three hours would come back reading as brand new, and the nudge
	// built on this would confidently report the wrong age: worse than the
	// no-age line it replaced, because that one at least did not claim a fact.
	// So it comes from the event's own TS wherever there is an event, and only
	// an observation made here and now (a stalled child) is stamped here.
	//
	// Zero is allowed and means "no time known": waitedFor renders it as no
	// age at all rather than as a very old one.
	At time.Time
	// Blocking marks a notice somebody is WAITING on, as opposed to one that
	// merely keeps them current.
	//
	// The distinction is load-bearing because `notices_wake = false` exists. It
	// was written for situational awareness, and its justification is the
	// comment in hookPoll: "nobody is blocked on knowing who joined a space".
	// True of a join. Not true of the answer to a request the agent SENT and
	// then stopped for: it asked, it is waiting, and by construction it is
	// doing nothing else. Filing both under one word meant an operator who
	// turned notices down to save tokens also turned off being woken when a
	// human approved a role grant or a mailbox handover, and nothing said so.
	//
	// Reported by the operator, who approved a request and then had to go and
	// tell the agent by hand.
	Blocking bool
	// Delivered informational notices remain available to authenticated pulls,
	// but a Stop that carried their text must not extend another turn for them.
	Delivered bool
}

// noteEvent records the events an agent needs told about, so hookPoll can
// deliver them. Called on the writer loop, from publish.
//
// Only events an agent did NOT cause: `agent.joined` for a self-service join is
// the agent's own tool result and repeating it back is noise. The distinguishing
// mark is in the data. `admitted_by` or `from_queue` mean somebody else moved
// you.
// joinedNotice distinguishes the joins somebody else caused from the ones the
// agent asked for. Returns "" for a self-service join: that is the agent's own
// tool result, and repeating it back trains agents to ignore the space.
func joinedNotice(ev core.Event) string {
	agent, _ := ev.Data["agent_id"].(string)
	if from, ok := ev.Data["merged_from"].(string); ok && from != "" {
		// The source agent is GONE. An agent told only "you joined X" would keep
		// addressing the agent it was working in, and every call would fail with a
		// agent it has no reason to think should be missing.
		by, _ := ev.Data["merged_by"].(string)
		return fmt.Sprintf(
			"agent %q was merged into agent %q by %s. %q no longer exists; "+
				"you are a member of %q, so post and announce there", from, agent, by, from, agent,
		)
	}
	if by, ok := ev.Data["admitted_by"].(string); ok && by != "" {
		return fmt.Sprintf(
			// Names the tool. This used to end "read the agent first", which is
			// advice pointing at nothing: there was no way to read an agent, and a
			// reviewing agent that took the instruction seriously had to ask a
			// human what the agent was about.
			"you were admitted to agent %q by %s: you may start; read it first with read_space(%q)",
			agent, by, agent,
		)
	}
	if q, ok := ev.Data["from_queue"].(bool); ok && q {
		return fmt.Sprintf(
			"you reached the front of the queue for agent %q and are now a member", agent,
		)
	}
	return ""
}

func (e *Engine) noteEvent(ev core.Event) {
	e.noteEventFor(ev, func(string) bool { return true })
}

// noteEventFor is noteEvent with a gate on WHO is told, so the rebuild after a
// restart can replay the ring and tell only the agents that have not caught
// up. Live processing wants everybody: the event is newer than any watermark.
func (e *Engine) noteEventFor(ev core.Event, wants func(agent string) bool) {
	if ev.Type == "message.withdrawn" {
		msg, _ := ev.Data["msg_serial"].(uint64)
		if !e.withdrawalReceiptBelongs(e.state.Messages[msg]) {
			return
		}
		e.clearNoticesFor(ev.To, msg) // withdrawal replaces earlier review/queue notices
	}
	if ev.Type == "agent.joined" {
		// And tell the people already in the space.
		//
		// This told the JOINER and nobody else, which answers "what did I just
		// join" and leaves the answer to "who turned up in my space" to whoever
		// re-reads the board. Somebody arriving in the space you are working in
		// is the definition of a thing that happened to you and that you could
		// not have inferred, which is what a notice is for. Asked for after a
		// fleet ran for a day without anyone noticing a new member: "agents
		// should be notified of things that concern them, including if another
		// agent joins their space."
		e.noteNewMember(ev, wants)
	}
	who, text, blocking := situationalNotice(ev)
	if who == "" || text == "" || !wants(who) {
		return
	}
	if ev.Type == "contact.escalated" {
		text = e.contactEventText(ev, text)
		if text == "" {
			return
		}
	}
	if ev.Type == "wake.turn_stuck" {
		text += e.codexTurnCauseHint(ev.Agent)
	}
	// The message this notice points at, when it points at one. ev.Serial is
	// the event; msg_serial is what the agent is told to read.
	msg, _ := ev.Data["msg_serial"].(uint64)
	e.pushNoticeKind(who, text, ev.Serial, msg, blocking, ev.TS, ev.Type)
}

func (e *Engine) contactEventText(ev core.Event, text string) string {
	if c := e.state.Contacts[ev.Serial]; c != nil && c.HostAgent == "" {
		if !c.MailboxFull && hasNoSessionOrHarness(e.state.Agents[c.Recipient]) {
			return ""
		}
		if c.Reason != "" {
			text += " " + contactFailureHint(c)
		}
	}
	if l := e.state.Agents[ev.Agent]; chatGPTContactURL(l) != "" || e.contactRecoveryAdvice(l) != "" {
		text += " " + strings.TrimSuffix(e.contactOpenHint(e.agentName(ev.Agent), l), ".") + "."
	}
	return text
}

// situationalNotice is what one event tells the agent it happened to: pure,
// so the rebuild and live processing cannot word the same event differently.
func situationalNotice(ev core.Event) (who, text string, blocking bool) {
	if who, text, blocking, handled := specialSituationalNotice(ev); handled {
		return who, text, blocking
	}
	switch ev.Type {
	case senderWakeDelayed, senderWakeFailed:
		who, blocking = ev.To, true
	case "message.withdrawn":
		who, text, blocking = ev.To, withdrawalNotice(ev), true
	case "agent.joined":
		who, text = ev.Agent, joinedNotice(ev)
	case "message.approved", "message.queued", "message.denied", "message.answered", "message.declined", "message.done":
		// The ANSWER goes to whoever asked.
		//
		// A request approved is the single most consequential thing that can
		// happen to an agent that asked for something: it may now do what it
		// could not do a moment ago, and it had no way to learn that short of
		// re-reading a message it had already sent. Nothing told it. Reported
		// as: "when you approve an agent's request they should be notified."
		who, text, blocking = ev.To, answeredNotice(ev), true
	case "message.queue_changed":
		who, text = ev.To, fmt.Sprintf("Queue position or priority changed for request %d; "+
			"read_mail has its current order", ev.Data["msg_serial"])
	case "message.progress":
		// Progress on work this agent asked for. NOT blocking: it is news
		// about a task, not the answer the sender stopped for, so it arrives
		// with the next thing that reaches the agent rather than waking it
		// once per milestone. done is the one that wakes.
		who, text = ev.To, progressNotice(ev)
	case "message.review":
		// The sender's verdict on a step goes to the WORKER. A flag can say
		// "stop, do this instead", so it is blocking and wakes an idle worker;
		// an acceptance is good news that waits for the next turn.
		who, text = ev.To, reviewNotice(ev)
		blocking = ev.Data["review"] == core.ReviewFlagged
	case "agent.absorbed":
		// Your agent just gained another space's members, its predicted footprint
		// and its outstanding announcements, which you may now be required to
		// acknowledge. You did not do this and cannot infer it.
		agent, _ := ev.Data["agent_id"].(string)
		from, _ := ev.Data["merged_from"].(string)
		by, _ := ev.Data["merged_by"].(string)
		gained, _ := ev.Data["gained"].(int)
		who, text = ev.Agent, fmt.Sprintf(
			"%s folded agent %q into %q: the agent you are in just gained %d member(s) "+
				"and anything %q had outstanding. Re-read %q before assuming it is still "+
				"the work you joined", by, from, agent, gained, from, agent,
		)
	case "agent.requeued":
		// Still waiting, but on a different agent, and told so, rather than
		// left holding a queue position in an agent that was deleted.
		agent, _ := ev.Data["agent_id"].(string)
		from, _ := ev.Data["merged_from"].(string)
		pos, _ := ev.Data["queue_position"].(int)
		owner, _ := ev.Data["owner"].(string)
		who, text = ev.Agent, fmt.Sprintf(
			"agent %q was merged into agent %q, which %s holds exclusively. %q no "+
				"longer exists and you are now position %d in %q's queue",
			from, agent, owner, from, pos, agent,
		)
	case "agent.evicted":
		agent, _ := ev.Data["agent_id"].(string)
		by, _ := ev.Data["by"].(string)
		if q, _ := ev.Data["from_queue"].(bool); q {
			// Never a member, so "stop work there" would be nonsense. What this
			// agent needs to know is that waiting is pointless now.
			who, text = ev.Agent, fmt.Sprintf(
				"%s removed you from the queue for agent %q: you are no longer waiting "+
					"for it and will not be admitted; find other work or ask %s why", by, agent, by,
			)
			break
		}
		who, text = ev.Agent, fmt.Sprintf(
			"you were removed from agent %q by %s: stop work there and coordinate before resuming", agent, by,
		)
	case "agent.exclusive":
		who, text = exclusiveNotice(ev)
	}
	return who, text, blocking
}

func specialSituationalNotice(ev core.Event) (who, text string, blocking, handled bool) {
	if core.IsExpiryEvent(ev.Type) && ev.Data["recipient_expiry"] == true {
		serial, _ := ev.Data["msg_serial"].(uint64)
		kind, _ := ev.Data["msg_type"].(string)
		return ev.To, expiryReceiptText(kind, serial), true, true
	}
	if ev.Type == "wake.turn_refused" {
		cause, _ := ev.Data["cause"].(string)
		text := fmt.Sprintf("Dibs observed a Codex model refusal (%s) for agent %q. %s",
			cause, ev.Agent, core.CodexRefusalHint)
		return ev.To, text, true, true
	}
	if ev.Type == "wake.turn_stuck" {
		text := fmt.Sprintf("Dibs observed consecutive Codex turn failures for agent %q. "+
			"Use diagnose_wake for the latest outcome.", ev.Agent)
		return ev.To, text, true, true
	}
	if ev.Type == core.EventClaudeColdOffered {
		if ev.To == "" {
			return "", "", false, true
		}
		return ev.To, fmt.Sprintf("Claude Desktop contact alert %d. The affected seats are on the Dibs board.",
			ev.Data["contact_serial"]), true, true
	}
	if ev.Type == "mailbox.full" {
		return ev.To, mailboxFullNoticeText(ev), true, true
	}
	if ev.Type == "contact.escalated" {
		if parent, _ := ev.Data["vouched_parent"].(string); parent != "" {
			text := fmt.Sprintf("%q is hosted by %q. Its unread mail waits for its parent to resume it.", ev.Agent, parent)
			return ev.To, text, true, true
		}
		if host, _ := ev.Data["headless_host"].(string); host != "" {
			text := fmt.Sprintf("%q is running headlessly under %q. Dibs cannot wake it. "+
				"Its unread mail waits for its next run.", ev.Agent, host)
			return ev.To, text, true, true
		}
		if ev.To == "" {
			return "", "", false, true
		}
		if ev.Data["mailbox_full"] == true {
			return ev.To, mailboxFullNoticeText(ev), true, true
		}
		return ev.To, fmt.Sprintf(
			"Dibs delivery unconfirmed for agent %q about unread mail; contact alert %d is also going to the person. "+
				"Read the board's contact_alerts; do not start or relocate its session on Dibs' behalf.",
			ev.Agent, ev.Data["contact_serial"]), true, true
	}
	if ev.Data["never_delivered"] == true {
		return ev.To, fmt.Sprintf(
			"Message %d expired before its recipient read it: %s. Read_mail for the outcome.",
			ev.Data["msg_serial"], ev.Data["detail"]), true, true
	}
	return "", "", false, false
}

func exclusiveNotice(ev core.Event) (string, string) {
	agent, _ := ev.Data["agent_id"].(string)
	owner, _ := ev.Data["owner"].(string)
	if owner == ev.Agent {
		return "", "" // your own tool result already said so
	}
	return ev.Agent, fmt.Sprintf("agent %q is now exclusive to %s", agent, owner)
}

// rebuildSituationalNotices restores, from the replayed event ring, every
// notice about something done TO an agent that it has not yet caught up to.
//
// Verdicts are rebuilt from state, because a terminal message the asker has
// not consumed is exactly the set still owed. "You were evicted", "you were
// admitted", "somebody joined your space" have no such anchor in state: the
// membership simply is what it is now. What they do have is the event, and
// the ring the daemon seeds from replay holds it. The gate is the same one
// the verdict rebuild uses: an agent has caught up to everything at or below
// its awareness watermark, so an event after it is news it has not had. A
// wake re-arms that watermark, and the cost of the gate erring that way is a
// repeated notice; the cost of erring the other way was the instruction
// itself disappearing. Bounded by maxNotices per agent, newest kept.
//
// Called once, in New, after the verdict rebuild and before the loop starts,
// so the maps are not shared yet.
func (e *Engine) rebuildSituationalNotices() {
	if e.state == nil {
		return
	}
	for _, ev := range e.ring {
		if strings.HasPrefix(ev.Type, "message.") || ev.Type == "mailbox.full" {
			continue // verdicts come from state, above; the rest carry no notice
		}
		serial := ev.Serial
		e.noteEventFor(ev, func(agent string) bool {
			// Retired, not Gone: an archived row resumes, and what it was
			// told before the restart (an eviction, an instruction to stop
			// exclusive work) is what it resumes to. Round ten of the
			// pre-release review found this still asking Gone(), five
			// rounds after the verdict rebuild stopped.
			l := e.state.Agents[agent]
			if l.Retired() {
				return false // includes a pruned recipient absent from the state
			}
			if durableContactNotice(ev.Type) && serial <= l.ContactNoticeReadAt {
				return false
			}
			return serial > l.AckedSerial && serial > l.CreatedSerial
		})
	}
}

// pushNotice queues one thing an agent must be told, for the wake path.
//
// Split out of noteEvent because not everything an agent needs telling is a
// ledger event. A subagent that stopped working is an observation about this
// machine, made by the supervision loop, with no op behind it and no serial of
// its own, but it is exactly what a notice is FOR: something that happened to
// you which you could not have inferred.
func (e *Engine) pushNotice(who, text string, serial uint64, at time.Time) {
	e.pushNoticeFor(who, text, serial, 0, at)
}

// pushNoticeFor is pushNotice plus the message the notice refers to.
func (e *Engine) pushNoticeFor(who, text string, serial, msg uint64, at time.Time) {
	e.pushNoticeAs(who, text, serial, msg, false, at)
}

// pushNoticeAs is pushNoticeFor plus whether somebody is waiting on it.
func (e *Engine) pushNoticeAs(who, text string, serial, msg uint64, blocking bool, at time.Time) {
	e.pushNoticeKind(who, text, serial, msg, blocking, at, "")
}

func (e *Engine) pushNoticeKind(who, text string, serial, msg uint64, blocking bool, at time.Time, kind string) {
	e.pushNoticeEntry(who, notice{Serial: serial, Msg: msg, Text: text, Blocking: blocking, At: at, Kind: kind})
}

func (e *Engine) pushNoticeEntry(who string, n notice) {
	if who == "" || n.Text == "" {
		return
	}
	if e.notices == nil {
		e.notices = map[string][]notice{}
	}
	// Bounded: an agent that never polls must not accumulate forever. The
	// newest matter most: being told you were admitted an hour ago and then
	// evicted is worse than being told only the eviction.
	// Obsolete contact warnings and consumed withdrawals must not occupy
	// protected blocking slots.
	e.notices[who] = slices.DeleteFunc(e.notices[who], func(old notice) bool {
		return !senderWakeNotice(old) && e.noticeObsolete(who, old)
	})
	for i := range e.notices[who] {
		old := &e.notices[who][i]
		if senderWakeNotice(*old) && old.Blocking && e.noticeObsolete(who, *old) {
			old.Blocking = false
		}
	}
	e.notices[who] = append(e.notices[who], n)
	if n := len(e.notices[who]); n > maxNotices {
		// BLOCKING ONES SURVIVE THE TRIM.
		//
		// This dropped the oldest, which is right for situational awareness and
		// wrong for a verdict. A `Blocking` notice is the answer to something
		// this agent asked and then stopped for; the request is terminal, so it
		// is not sitting in anybody's inbox and check_in cannot reconstruct it.
		// Sixteen later "somebody joined your space" notices therefore erased an
		// approval outright, and the agent waited for an answer that had already
		// been given. That is the failure the Blocking flag was added for,
		// reappearing one layer down.
		e.notices[who] = trimNotices(e.notices[who], maxNotices)
	}
}

// takeNotices returns everything an agent has outstanding, without consuming
// or throttling the information. pendingNotices and check_in use this raw view.
//
// It used to DELETE on read, and the read path is hook_poll, which is
// token-less, because a harness lifecycle hook has no token. So any holder of
// the coordination secret could name a peer's session and consume that peer's
// one-shot notices: the peer was never told it had been admitted, promoted or
// evicted, and nothing anywhere recorded that the notice had been taken.
//
// Throttling this raw view has the same failure: a peer can suppress information
// before the agent's authenticated checkpoint reads it. This read therefore
// mutates nothing. Presentation timing lives separately in dueNoticeLines:
// socket delivery followed by actual turn activity, or a delivering hook,
// bounds duplicate nudges while check_in still delivers the complete queue.
// A holder of the session capability can suppress a token-less nudge; it cannot
// spend the notice itself through this raw read. Authenticated reads clear
// generic news; complete outcome and contact presentations are consumed
// separately by the renderer after a delivering hook has carried them.
func noticeFromOutcome(group outcomeGroup, u outcomeUnit) notice {
	return notice{
		Kind: u.kind, Serial: u.serial, Msg: group.message.Serial,
		Text: u.text, At: u.at, Blocking: u.blocking, ReadParent: true,
	}
}

func (e *Engine) takeNotices(agent string) []notice {
	return e.selectNotices(agent, func(notice) bool { return true })
}

func (e *Engine) unseenNotices(agent string) []notice {
	return e.selectNotices(agent, func(n notice) bool { return e.noticeDue(agent, n) })
}

func (e *Engine) selectNotices(agent string, include func(notice) bool) []notice {
	var out []notice
	for _, n := range e.notices[agent] {
		// Sent-request updates are projected from the retained envelope.
		if e.state != nil {
			m := e.state.Messages[n.Msg]
			if e.noticeObsolete(agent, n) || cachedNoticeHasEnvelope(m, agent, n) {
				continue
			}
		}
		if include(n) {
			out = append(out, n)
		}
	}
	count := 0
	for _, group := range e.outcomeGroups(agent) {
		for _, u := range group.units {
			if count == maxInlineOutcomes {
				break
			}
			n := noticeFromOutcome(group, u)
			if include(n) {
				out = append(out, n)
				count++
			}
		}
		if count == maxInlineOutcomes {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Serial < out[j].Serial })
	return out
}

// Terminal does not itself make a withdrawal obsolete: its recipient must
// still read or acknowledge that receipt. Once consumed, neither the generic
// cache's counters nor its capacity can keep the old blocking pointer alive.
// The same predicate serves insertion and every outstanding-notice read.
func (e *Engine) noticeObsolete(agent string, n notice) bool {
	if e.contactNoticeObsolete(agent, n) {
		return true
	}
	if e.state == nil {
		return false
	}
	m := e.state.Messages[n.Msg]
	if senderWakeNotice(n) {
		return e.senderWakeNoticeObsolete(agent, n, m)
	}
	if core.IsExpiryEvent(n.Kind) {
		if m == nil {
			return true
		}
		if m.To == agent && m.From != agent {
			return !m.ExpiryReceiptOwed() || !e.recipientReceiptBelongs(m)
		}
	}
	return m != nil && m.State == core.MsgStateWithdrawn &&
		(m.Consumed || !e.withdrawalReceiptBelongs(m))
}

func cachedNoticeHasEnvelope(m *core.Message, agent string, n notice) bool {
	// A coordinator may also have sent the source request. Its contact alert
	// is separate news, not an outcome reconstructed from that request.
	return n.Kind != "contact.escalated" && !senderWakeNotice(n) && m != nil &&
		((m.From == agent && m.Expecting()) || (m.To == agent && noticeIsReview(m, n.Serial)))
}

// pendingNotices returns every notice an agent has outstanding, regardless of
// whether the wake path has shown it. This is the PULL path: the wake nudge is
// best-effort and a peer can interfere with it, so the agent's own
// token-authenticated call is what actually has to be complete.
func (e *Engine) pendingNotices(agent string) []string {
	budget := mailQuoteBudget
	lines, _ := e.presentUpdates(agent, &budget, nil)
	return lines
}

// oldestNotice is the age of the shown outstanding items (the view is bounded),
// or the zero time if none of them knows when it happened.
//
// Use the same outstanding view as presentation. The raw pointer cache can
// still hold a verdict after inbox has durably read it; borrowing that stale
// timestamp makes fresh mail or a fresh update look hours old. Conversely an
// outstanding outcome reconstructed from the envelope may have no cache entry.
// Notices with no time are skipped: unknown age must not become ancient mail.

// clearNoticesFor drops the notices that pointed at one message, leaving the
// rest outstanding.
//
// Narrower than AckNotices deliberately: reading one message says nothing about
// the others, and clearing them all would swap a nagging channel for a lossy
// one, which is the worse of the two failures.
func (e *Engine) clearNoticesFor(agent string, serial uint64) {
	all := e.notices[agent]
	if len(all) == 0 {
		return
	}
	kept := all[:0]
	for _, n := range all {
		// Match on the MESSAGE the notice pointed at, not the event that
		// produced it. Those differ by a few serials and matching the wrong one
		// is why this cleared nothing the first time.
		if n.Msg != serial {
			kept = append(kept, n)
		}
	}
	if len(kept) == 0 {
		delete(e.notices, agent)
		return
	}
	e.notices[agent] = kept
}

// blockingNotices counts the notices somebody is WAITING on: answers to
// requests this agent sent and then stopped for.
//
// Separate from len(notices) because the operator can turn ordinary notices
// down, and must not thereby turn off being woken for an approval.
func (e *Engine) blockingNotices(agent string) int {
	n := 0
	for _, x := range e.takeNotices(agent) {
		if x.Blocking {
			n++
		}
	}
	return n
}

// AckNotices drops an agent's notices for good. Called on a TOKEN-authenticated
// read, which is the only place we know the agent itself is asking.
func (e *Engine) AckNotices(agent string) { delete(e.notices, agent) }

// answeredNotice says what an answer to your own request means for you.
//
// The disposition alone ("approved") is not enough: the useful sentence is what
// you may now do, or what you should stop waiting for. An approval that granted
// a role or moved a mailbox says so, because those change what the next call
// will do and the agent has no other way to find out.
func answeredNotice(ev core.Event) string {
	by := ev.Agent
	serial, _ := ev.Data["msg_serial"].(uint64)
	switch ev.Type {
	case "message.queued":
		return fmt.Sprintf("%s queued your request (msg %d) at #%v; accepted for later, not started",
			by, serial, ev.Data["queue_position"])
	case "message.approved":
		s := fmt.Sprintf("%s APPROVED your request (msg %d)", by, serial)
		if g, _ := ev.Data["granted"].(string); g == core.PermRelocate {
			return s + ": you may now move a closed agent to another environment with " +
				"relocate. Calls that failed with E_NOT_PERMITTED will work now"
		}
		if role, ok := ev.Data["granted"].(string); ok && role != "" {
			return s + fmt.Sprintf(": you now hold the %s role. Re-read the board; "+
				"calls that failed with E_NOT_%s will work now. %s",
				role, strings.ToUpper(role), staffBriefing(role))
		}
		if from, ok := ev.Data["adopted"].(string); ok && from != "" {
			return s + fmt.Sprintf(": %q's mail is now delivered to you. Call inbox: "+
				"it is there now and was not before", from)
		}
		if from, _ := ev.Data["merged_from"].(string); from != "" {
			return s + fmt.Sprintf(": %q was merged into %q; the repair is complete", from, ev.Data["merged_into"])
		}
		return s + ". Read it with read_mail to see what they said"
	case "message.done":
		if d, _ := ev.Data["deliverable"].(string); d != "" {
			return fmt.Sprintf("%s reports your request DONE (msg %d): delivered at %s. "+
				"read_mail has what it said", by, serial, d)
		}
		return fmt.Sprintf("%s reports your request DONE (msg %d): the work it approved is "+
			"delivered. read_mail has what it said", by, serial)
	case "message.denied":
		return fmt.Sprintf("%s DENIED your request (msg %d). Do not retry the same ask "+
			"without new reasoning; read_mail has whatever they said", by, serial)
	case "message.declined":
		return fmt.Sprintf("%s declined to answer (msg %d): they are entitled to, and "+
			"nothing is coming. Ask somebody else or proceed without it", by, serial)
	default: // answered
		return fmt.Sprintf("%s answered your question (msg %d): read_mail(%d)",
			by, serial, serial)
	}
}

// rebuildBlockingNotices restores the notices a verdict creates, from state.
//
// Notices are engine-ephemeral by design, and the architecture's rule is that
// such a view must be REBUILDABLE. Nothing rebuilt this one: an approval became
// a blocking notice only in live publish processing, so a daemon restart
// between the approval and the asker's next turn boundary lost it outright. The
// effect stayed ledgered and correct, and the agent that asked was never told:
// hook_poll, [wake.exec] and check_in all saw nothing, and it waited
// indefinitely for news that had already happened. That is the precise failure
// the blocking notice was added to prevent, arriving through the one event
// nobody replays.
//
// FROM STATE, not from the event ring. state == fold(ledger), so a terminal
// message its asker has not consumed is exactly the set still owed, and it
// cannot drift from whatever the ring happens to still hold after eviction.
// THE ASKER'S OWN WATERMARK, not Message.Consumed. Consumed was the obvious
// field and it is about the wrong party: the RECIPIENT consumes a message when
// they answer it, so every verdict is consumed the instant it exists and the
// first version of this rebuilt nothing at all. The unit test set the field by
// hand and passed. An end-to-end run against a real daemon restart is what
// showed it, which is the whole reason for running one.
//
// AckedSerial is the awareness-gate watermark, it is replayable state, and it
// answers the actual question: the asker has caught up to everything at or
// below it, so a verdict that landed after it is news it has not had.
//
// Called once, before the loop starts, so the maps are not shared yet.
// dropNoticesWithoutMail forgets pointers into evicted mail. Sender wake
// updates keep a bounded, hidden acknowledgement target.
//
// The rebuild at construction runs before the boot sweep, and the sweep
// deletes consumed terminal mail past its retention: an answered request
// older than that produced a blocking notice at boot and lost its message a
// moment later, so the agent was woken, told to read_mail(N), and answered
// E_NO_MESSAGE, on every restart. The same can happen to a live notice at
// any periodic sweep. Called after each. Found by the pre-release review,
// round thirty-three.
func (e *Engine) dropNoticesWithoutMail() {
	for agent, list := range e.notices {
		kept := list[:0]
		for _, n := range list {
			if n.Msg != 0 && e.state.Messages[n.Msg] == nil && !senderWakeNotice(n) {
				continue
			}
			kept = append(kept, n)
		}
		if len(kept) == 0 {
			delete(e.notices, agent)
			continue
		}
		e.notices[agent] = kept
	}
}

func (e *Engine) rebuildBlockingNotices() {
	if e.state == nil {
		return
	}
	e.rebuildRecipientReceipts()
	owed := make([]*core.Message, 0, 8)
	for _, m := range e.state.Messages {
		if e.stillOwed(m) {
			owed = append(owed, m)
		}
	}
	// BY WHEN THE VERDICT HAPPENED, which is VerdictSerial and not the serial of
	// the request. Map order is random and the notice list keeps the newest
	// sixteen, so the order here decides what survives a rebuild; sorting by the
	// request serial inserted a very old question answered a moment ago FIRST,
	// where the trim discards it, and kept older verdicts for newer requests.
	// That is the opposite of the "newest win" the trim promises, and the
	// difference only shows once more than sixteen are owed at once.
	sort.Slice(owed, func(i, j int) bool {
		if owed[i].VerdictSerial() != owed[j].VerdictSerial() {
			return owed[i].VerdictSerial() < owed[j].VerdictSerial()
		}
		return owed[i].Serial < owed[j].Serial
	})
	for _, m := range owed {
		ev := core.Event{
			Type: verdictEvent(m.State), Agent: m.To, To: m.From,
			Serial: m.VerdictSerial(),
			// TS, because the notice takes its age from the event, and a
			// rebuilt event with no TS gives a notice no age at all.
			//
			// TerminalAt is when the verdict actually happened, which is set on
			// the same transition as the verdict serial. Left unset, every notice restored
			// after a restart came back ageless, so a notice-only nudge went
			// back to printing identical bytes forever: exactly the habituation
			// the age was added to remove, reappearing on every restart. The
			// comment three lines down already asks for more than that, and it
			// is right: an agent must not be able to tell that its board
			// restarted from the wording of its own mail, and an age that
			// vanishes tells it.
			TS:   m.TerminalAt,
			Data: map[string]any{"msg_serial": m.Serial},
		}
		// The same extras publish puts on the live event, so the rebuilt line
		// reads identically: an agent must not be able to tell that its board
		// restarted from the wording of its own mail.
		if m.Grant != "" && m.State == core.MsgStateApproved {
			ev.Data["granted"] = m.Grant
		}
		if m.Adopt != "" && m.State == core.MsgStateApproved {
			ev.Data["adopted"] = m.Adopt
		}
		if m.Merge != nil && m.State == core.MsgStateApproved {
			ev.Data["merged_from"], ev.Data["merged_into"] = m.Merge.From, m.Merge.Into
		}
		if m.State == core.MsgStateQueued {
			ev.Data["queue_position"] = e.state.QueuePosition(m)
		}
		text := answeredNotice(ev)
		if m.ExpireDetail != "" {
			text = e.outcomeHeader(m)
		}
		e.pushNoticeKind(m.From, text, m.VerdictSerial(), m.Serial, true, ev.TS, ev.Type)
	}
}

// stillOwed reports whether this message's verdict is news its asker has not
// had. Split out to keep the rebuild under the complexity limit, which is worth
// keeping here: this decides what an agent is told after a restart.
func (e *Engine) stillOwed(m *core.Message) bool {
	if m == nil || m.From == "" || m.VerdictSerial() == 0 || verdictEvent(m.State) == "" {
		return false
	}
	// Retired, not Gone: archived is idle and resumable, and an answer that
	// arrived while the asker was away is exactly what it resumes to. Round
	// five of the pre-release review found this still asking Gone().
	asker := e.state.Agents[m.From]
	if asker.Retired() {
		return false // nobody left to tell
	}
	// The asker READ this outcome, and read_mail ledgered that (#76). Before
	// that record existed the only watermark was AckedSerial, which moves on
	// check_in alone, so a restart between the read and the next check_in
	// handed the same notice back.
	if m.OutcomeReadAt != 0 {
		return false
	}
	// AckedSerial is the awareness watermark: at or below it, the agent has
	// caught up and telling it again is a duplicate.
	return m.VerdictSerial() > asker.AckedSerial
}

// verdictEvent names the outcome event for an ask.
func verdictEvent(state string) string {
	switch state {
	case core.MsgStateQueued:
		return "message.queued"
	case core.MsgStateApproved:
		return "message.approved"
	case core.MsgStateDenied:
		return "message.denied"
	case core.MsgStateAnswered:
		return "message.answered"
	case core.MsgStateDone:
		return "message.done"
	case core.MsgStateDeclined, core.MsgStateExpiredSilent, core.MsgStateExpiredDormant, core.MsgStateExpiredDead:
		return "message." + state
	}
	return ""
}

// WHAT A RESTART STILL LOSES, said here because the paragraph above used to
// imply it lost nothing that mattered.
//
// Only verdicts are rebuilt. A notice about something that HAPPENED TO an agent
// (joined, admitted, absorbed, requeued, evicted, told to stop exclusive work)
// is created during live processing and is gone. Some of the resulting board
// state can be inferred by looking, and the causal half cannot: who did it, why,
// and above all the imperative ones, where an agent that was told to stop can
// carry on because the instruction evaporated. That is a real gap and issue #75
// is where it is being worked, not a cost worth waving through in a comment.

// noteNewMember tells the existing members that somebody joined.
//
// Not the joiner, who already knows and gets joinedNotice, and not a member
// who is the joiner. One line: who, and where. Whether that matters is the
// reader's call, which is the whole posture of this product.
func (e *Engine) noteNewMember(ev core.Event, wants func(agent string) bool) {
	// Guarded, because noteEvent runs on the event path and must not be able to
	// take the daemon down over a notice. A zero-value Engine has no state at
	// all, which is how the existing notice tests are built, and a nil map
	// dereference here would be a panic in the writer's own goroutine.
	if e.state == nil {
		return
	}
	spaceID, _ := ev.Data["agent_id"].(string)
	sp := e.state.Spaces[spaceID]
	if sp == nil {
		return
	}
	joiner := ev.Agent
	auto, _ := ev.Data["auto"].(bool)
	how := "joined"
	if auto {
		how = "was joined automatically, on a work-overlap match, to"
	}
	for member, m := range sp.Members {
		if member == joiner || !wants(member) {
			continue
		}
		// YOU WERE IN THE SPACE WHEN IT HAPPENED, or it is not news for
		// you. Membership is read from the board as it is NOW, and on a
		// restart this runs over the whole ring: every join a space ever
		// saw was announced to every member it has today, including the
		// ones who arrived later and were never owed it. Those are not
		// merely noise. The queue is bounded at maxNotices and keeps the
		// newest, so seventeen restored joins evict an eviction the agent
		// had not read, which is the one instruction this rebuild exists
		// to preserve. Round sixty-four of the pre-release review.
		//
		// A membership with no serial is one recorded before the field,
		// and behaves as it always did: told.
		if m != nil && m.JoinedSerial > 0 && m.JoinedSerial > ev.Serial {
			continue
		}
		e.pushNotice(member,
			fmt.Sprintf("%s %s the space %q you are in", joiner, how, spaceID),
			ev.Serial, ev.TS)
	}
}

// staffBriefing tells a new role-holder what it can now DO.
//
// "Calls that failed will work now" is true and useless: it names no call. A
// coordinator was granted the role, asked to reconcile three abandoned agents,
// read `prune`'s description saying "never a peer", concluded the product could
// not do it, and told the operator so. It could: the description was written for
// ordinary agents and never mentioned the role. The powers existed and nothing
// on the wire said so.
//
// So the grant carries the briefing, because that is the one moment the agent is
// certain to be reading, and dibs://staff carries the rest.
func staffBriefing(role string) string {
	switch role {
	case core.RoleCoordinator:
		// "You still cannot READ another agent's mail" was false about the
		// capability named in the same sentence. Adoption moves a dormant
		// agent's mailbox ONTO a live one, and the point of doing that is to
		// read it. core/roles.go and dibs://staff both state the exception; the
		// briefing that a newly promoted agent is guaranteed to read denied it,
		// which is the worst place of the three to be wrong.
		return "As coordinator you are STAFF, not a louder agent: you may adopt_agent " +
			"an abandoned mailbox onto a live agent, prune a dormant peer's row and its " +
			"stale declarations, force_release a claim, and evict or close a space. You " +
			"cannot inspect a peer's mail: all_mail(census: true) counts what is in a " +
			"mailbox and who is waiting on an answer, and that is all of it you see, " +
			"because breadth is not intrusion. Adoption moves custody, not contents: " +
			"adopt onto whoever should hold the mail, and onto yourself only with the " +
			"human present, since that makes you its reader. Read dibs://staff before " +
			"using any of them."
	default:
		return "Read dibs://staff for what the role lets you do."
	}
}

// trimNotices keeps the newest `limit`, sacrificing situational notices before
// blocking ones.
//
// Order is preserved within each group, so what an agent reads still reads
// chronologically. If there are more blocking notices than the limit, the
// newest of those win: an agent with sixteen unanswered requests has a problem
// that dropping the seventeenth verdict does not make worse.
func trimNotices(all []notice, limit int) []notice {
	if len(all) <= limit {
		return all
	}
	// BY POSITION, never by value.
	//
	// The first version selected `limit` entries and then rebuilt the result by
	// matching (Serial, Text) back against the original. That pair is not an
	// identity: supervisor notices deliberately use serial zero, so a repeated
	// stall and recovery for one observation produces entries that are equal in
	// both fields. Seventeen identical notices each matched one of the sixteen
	// selected, so all seventeen came back and every further push grew the list
	// again: a bound that fails open, in the function added to enforce it.
	//
	// Indices are unique whatever the contents are.
	keep := make([]bool, len(all))
	kept := 0
	for pass := 0; pass < 2 && kept < limit; pass++ {
		wantBlocking := pass == 0
		for i := len(all) - 1; i >= 0 && kept < limit; i-- {
			if !keep[i] && all[i].Blocking == wantBlocking {
				keep[i], kept = true, kept+1
			}
		}
	}
	out := make([]notice, 0, kept)
	for i, n := range all {
		if keep[i] {
			out = append(out, n)
		}
	}
	return out
}

// progressNotice says what moved on a task this agent asked for.
func progressNotice(ev core.Event) string {
	serial, _ := ev.Data["msg_serial"].(uint64)
	reached, _ := ev.Data["reached"].(int)
	total, _ := ev.Data["total"].(int)
	s := fmt.Sprintf("%s reports progress on your request (msg %d)", ev.Agent, serial)
	if label, _ := ev.Data["label"].(string); label != "" {
		s += fmt.Sprintf(": reached %q", label)
	}
	if total > 0 {
		s += fmt.Sprintf(", %d of %d milestones", reached, total)
	}
	if a, _ := ev.Data["artifact"].(string); a != "" {
		s += ", to check at " + a
	}
	s += fmt.Sprintf(". Read read_mail(msg_serial:%d), or dismiss this event with ack(msg_serial:%d)", serial, ev.Serial)
	if milestone, _ := ev.Data["milestone"].(int); milestone > 0 {
		s += fmt.Sprintf(". Optional review: respond(msg_serial:%d, disposition:\"accept\"|\"flag\", "+
			"milestone:%d); flag includes body", serial, milestone)
	}
	return s
}

// reviewNotice tells a worker what the sender of its task thinks of a step.
func reviewNotice(ev core.Event) string {
	serial, _ := ev.Data["msg_serial"].(uint64)
	step := "the work"
	if label, _ := ev.Data["label"].(string); label != "" {
		step = fmt.Sprintf("%q", label)
	}
	if ev.Data["review"] == core.ReviewFlagged {
		return fmt.Sprintf("%s FLAGGED %s on the request you are doing (msg %d): read_mail(msg_serial:%d) has what "+
			"is wrong or what to do instead. The task is still yours; ack(msg_serial:%d) dismisses this event only",
			ev.Agent, step, serial, serial, ev.Serial)
	}
	return fmt.Sprintf("%s accepted %s on the request you are doing (msg %d). "+
		"Read read_mail(msg_serial:%d), or dismiss this event with ack(msg_serial:%d)",
		ev.Agent, step, serial, serial, ev.Serial)
}
