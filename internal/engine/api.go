// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	hostdisplay "github.com/agenxy/dibs/internal/hostname"
)

// request and reply carry submissions across the single-writer boundary.
type request struct {
	capacity     *registerCapacityPlan
	op           *core.Op
	fn           func() core.Result
	reply        chan reply
	invite       *Invitation
	host         hostRequest
	service      core.ServicePrincipal
	finish       func()
	receipt      chan core.Result
	attempt      *SendAttempt
	stage        *RequestStageTrace
	firstCheckIn *atomic.Bool
	process      harnessenv.SessionProcess
	// prepaid: the op is one leg of a fan-out whose caller already paid the
	// rate limit once for the whole of it (Broadcast).
	prepaid bool
}

type reply struct {
	res core.Result
	err error
}

type checkInReceiptKey struct{}

// WithCheckInReceipt observes the writer's first-check-in decision without
// changing the core result, its projections, or the ledger.
func WithCheckInReceipt(ctx context.Context) (context.Context, func() bool) {
	first := new(atomic.Bool)
	return context.WithValue(ctx, checkInReceiptKey{}, first), first.Load
}

// Do submits one mutating op to the loop and waits.
func (e *Engine) Do(ctx context.Context, op *core.Op) (core.Result, error) {
	if _, scoped := ServicePrincipalFrom(ctx); scoped && (op == nil || op.Kind != core.OpServiceNotify) {
		return nil, core.ServiceScopeError()
	}
	if op != nil && op.Kind == core.OpRegister {
		res, err := e.registerWithCapacity(ctx, op)
		if err == nil {
			e.addBindingAdvice(ctx, op, res)
		}
		return res, err
	}
	first, _ := ctx.Value(checkInReceiptKey{}).(*atomic.Bool)
	req := request{
		op: op, reply: make(chan reply, 1), receipt: sendReceiptFrom(ctx), attempt: sendAttemptFrom(ctx),
		prepaid:      fanoutPrepaid(ctx),
		process:      sessionProcessFrom(ctx),
		firstCheckIn: first,
	}
	if op != nil && op.Kind == core.OpPutBlob {
		e.holdRegistration(&req, op.Blob)
	}
	res, err := e.send(ctx, req)
	if err == nil {
		e.addBindingAdvice(ctx, op, res)
	}
	if err == nil && res != nil && res["human_route"] == "desktop" {
		e.humanSendPresentation(res, op.MsgType == core.MsgRequest || op.MsgType == core.MsgQuestion)
	}
	return res, err
}

// query runs fn inside the loop (read-consistent; may itself exec system ops).
func (e *Engine) query(ctx context.Context, fn func() core.Result) (core.Result, error) {
	req := request{fn: fn, reply: make(chan reply, 1)}
	return e.send(ctx, req)
}

func (e *Engine) send(ctx context.Context, req request) (core.Result, error) {
	req.host = hostRequestFrom(ctx)
	req.service, _ = ServicePrincipalFrom(ctx)
	if i, ok := InvitationFrom(ctx); ok {
		req.invite = &i
	}
	if err := ctx.Err(); err != nil {
		req.complete()
		return nil, err
	}
	if !req.attempt.maySubmit() {
		req.complete()
		return nil, context.Canceled
	}
	req.stage = requestStageTraceFrom(ctx)
	var previous string
	if req.stage != nil {
		previous, _ = req.stage.current()
		req.stage.mark("writer_wait")
	}
	enqueued := req.attempt.StartStage("enqueue_wait")
	select {
	case e.ops <- req:
		enqueued()
	case <-ctx.Done():
		enqueued()
		req.complete() // enqueue failed: ownership never passed to the writer
		return nil, ctx.Err()
	case <-e.stopping:
		enqueued()
		req.complete()
		return nil, context.Canceled
	}
	// Unbuffered admission transfers this request to the writer, which always
	// replies. Do not select stopping here: a committed advisory still needs
	// its successful reply to save its revisions while Run joins the sender.
	select {
	case r := <-req.reply:
		if req.stage != nil && ctx.Err() == nil {
			req.stage.mark(previous)
		}
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// authRead performs the read-path phases (SPEC §2): auth, rate, ledgered wake,
// ephemeral touch, durable checkpoint coalescing. Must run inside the loop.
// Returns nil (with an error result set) if the caller is not authenticated.
func (e *Engine) authRead(ctx context.Context, token string, now time.Time) (*core.Agent, core.Result) {
	return e.authReadFor(ctx, token, now, core.HumanAuthorityHumanWrite)
}

func (e *Engine) authReadFor(
	ctx context.Context, token string, now time.Time, action core.HumanAuthorityAction,
) (*core.Agent, core.Result) {
	l, refused := e.authObserveFor(token, now, action)
	if refused != nil {
		return nil, refused
	}
	e.wakeIfSleeping(l, now)
	if err := e.noteAuthenticatedContact(l, sessionProcessFrom(ctx), now); err != nil {
		return nil, core.Result{"error": err}
	}
	e.touchDurable(l, now)
	return l, nil
}

// authObserve admits background observation, not a turn. Event polling and
// subscriptions have identical authentication and rate limits, but neither
// wakes a sleeping row nor refreshes the model's activity or checkpoint clock.
// Otherwise a watcher after Stop makes an idle session permanently busy.
func (e *Engine) authObserve(token string, now time.Time) (*core.Agent, core.Result) {
	return e.authObserveFor(token, now, core.HumanAuthorityHumanWrite)
}

func (e *Engine) authObserveFor(
	token string, now time.Time, action core.HumanAuthorityAction,
) (*core.Agent, core.Result) {
	l := e.credentialAgent(token)
	if l == nil {
		return nil, core.Result{"error": core.ErrBadToken}
	}
	if err := e.admitHumanAuthorityActorLocked(l, action); err != nil {
		return nil, core.Result{"error": err}
	}
	if !e.allow(l.ID, now) {
		return nil, core.Result{"error": core.ErrRateLimited}
	}
	return l, nil
}

// SubscribeInfo resolves what a subscriptions/listen (SEP-2575) request needs:
// the current serial to stream from, and (if an agent token is supplied) the
// authenticated agent id so an inbox subscription can be scoped to it. An empty
// token is allowed (board-only subscription); a bad token errors.
func (e *Engine) SubscribeInfo(ctx context.Context, token string) (string, uint64, error) {
	return e.subscribeInfo(ctx, token, nil)
}

func (e *Engine) subscribeInfo(
	ctx context.Context, token string, seat *subscriptionSeat,
) (agentID string, since uint64, err error) {
	res, qerr := e.query(ctx, func() core.Result {
		now := time.Now()
		if token == "" {
			return core.Result{"since": e.state.Serial}
		}
		// AUTHENTICATED, NOT SEEN. A subscription is the bridge's machinery,
		// opened at registration and reopened on every reconnect; it says the
		// session's process is alive, not that the model is mid-turn. Counting
		// it as contact put the agent "recently in touch" AFTER its own Stop
		// hook, so a question that arrived next was deferred for the whole
		// cooldown against a turn that had ended: the two-host suite's wake
		// stopped firing the moment remote agents were given the recency
		// check local ones have. The rate limit still applies; the liveness
		// stamps and the wake-if-sleeping do not, since the agent did nothing.
		// Round nine of the pre-release review, through that suite.
		l, refused := e.authObserve(token, now)
		if refused != nil {
			return refused
		}
		if seat != nil {
			*seat = e.recoveryClock.openSubscription(l, seat.connection)
		}
		return core.Result{"agent_id": l.ID, "since": e.state.Serial}
	})
	if qerr != nil {
		return "", 0, qerr
	}
	if e2, ok := res["error"].(error); ok {
		return "", 0, e2
	}
	agentID, _ = res["agent_id"].(string)
	since, _ = res["since"].(uint64)
	return agentID, since, nil
}

// ConfirmBridgeCredential returns the seat authenticated by this token without
// refreshing its lease or marking mail delivered.
func (e *Engine) ConfirmBridgeCredential(ctx context.Context, token string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		agent, refused := e.authObserve(token, time.Now())
		if refused != nil {
			return refused
		}
		if agent.Status == core.StatusClosed {
			return core.Result{"error": core.ErrBadToken}
		}
		return core.Result{"agent_id": agent.ID, "created_serial": agent.CreatedSerial, "node_id": e.state.NodeID}
	})
}

// InboxFor returns the caller's decrypted mailbox for a resources/read of
// dibs://inbox (marks pending delivered, same as the inbox tool).
func (e *Engine) InboxFor(ctx context.Context, token string) (core.Result, error) {
	return e.InboxPage(ctx, token, "", 0)
}

// EventsSince returns buffered events after serial. Metadata only: never
// marks delivery (SPEC §8). all=true is the human observer path (no token).
func (e *Engine) EventsSince(ctx context.Context, token string, serial uint64, all bool) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		now := time.Now()
		agent := ""
		if !all {
			l, errRes := e.authObserve(token, now)
			if errRes != nil {
				return errRes
			}
			agent = l.ID
		}
		serial = clampCursor(serial, e.ringFloor())
		if floor := e.ringFloor(); serial+1 < floor {
			return core.Result{"error": errCursorTooOld(floor)}
		}
		return core.Result{"events": e.eventsSince(serial, agent, all), "serial": e.state.Serial}
	})
}

// RecentEvents is the newest n events the caller may see, oldest first: the
// board panel's Activity tab.
//
// The tab used to be filled only by await_events, the one call that returns
// events as its answer, and the agents a human actually opens the panel
// beside (a ChatGPT thread reached from a notification) never make it. So the
// tab was blank on every panel anybody looked at. Metadata only, like
// EventsSince, and it marks nothing delivered.
func (e *Engine) RecentEvents(ctx context.Context, token string, n int) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		l, errRes := e.authObserve(token, time.Now())
		if errRes != nil {
			return errRes
		}
		// From the newest end: the ring holds up to 65,536 events and the
		// panel wants a few dozen.
		evs := []core.Event{}
		for i := len(e.ring) - 1; i >= 0 && len(evs) < n; i-- {
			if visibleTo(e.ring[i], l.ID) {
				evs = append(evs, e.ring[i])
			}
		}
		slices.Reverse(evs)
		return core.Result{"events": evs, "serial": e.state.Serial}
	})
}

func filterEvents(evs []core.Event, agent string, all bool) []core.Event {
	if all {
		return evs
	}
	var out []core.Event
	for _, ev := range evs {
		if visibleTo(ev, agent) {
			out = append(out, ev)
		}
	}
	return out
}

func (e *Engine) eventsSince(serial uint64, agent string, all bool) []core.Event {
	i := 0
	for i < len(e.ring) && e.ring[i].Serial <= serial {
		i++
	}
	return filterEvents(e.ring[i:], agent, all)
}

// visibleTo is whether an agent may see an event: anything addressed to
// nobody in particular, to it, or done by it.
func visibleTo(ev core.Event, agent string) bool {
	return ev.To == "" || ev.To == agent || ev.Agent == agent
}

// ResyncFor is what a subscriber missed when its cursor is older than the
// ring: the events the ring would have held, rebuilt from the mail itself.
// The ring is the record of what happened; the mail is the record of what is
// still owed, and when the first is gone the second is enough to wake an
// agent that has something waiting. Three things are owed:
//
//   - a message.sent for mail that arrived after the cursor and is not yet
//     terminal;
//   - a message.adopted for blocking mail moved in after the cursor, whose
//     own serial is older than the move and may be older than the cursor;
//   - the verdict on a question or request THIS agent sent, given after the
//     cursor: the sender's side of the same gap, which the first cut of this
//     left out. Responding marks the message consumed (SPEC §8), so the
//     cursor is the only record of whether the sender's subscriber saw it,
//     and a repeat coalesces on the bridge where a loss does not. Found by
//     the pre-release review, round thirty-one.
//
// BY AGENT ID, NOT BY TOKEN, and off the rate budget: this is the daemon's
// own work on behalf of a subscriber it has already authenticated, and
// charging it as a call meant the listen that spent the agent's last token
// got an empty resync. Found by the pre-release review, round thirty-four.
func (e *Engine) ResyncFor(ctx context.Context, agentID string, cursor uint64) ([]core.Event, error) {
	res, err := e.query(ctx, func() core.Result {
		l := e.state.Agents[agentID]
		if l == nil {
			return core.Result{"error": core.ErrBadToken}
		}
		return core.Result{"events": resyncEvents(e.state, l, cursor)}
	})
	if err != nil {
		return nil, err
	}
	if e, ok := res["error"].(error); ok {
		return nil, e
	}
	evs, _ := res["events"].([]core.Event)
	return evs, nil
}

// resyncEvents is the decision behind ResyncFor, split from the query so it
// can be tested without an engine loop (see AGENTS.md on zero-value engines).
func resyncEvents(st *core.State, l *core.Agent, cursor uint64) []core.Event {
	var evs []core.Event
	for _, m := range st.Inbox(l.ID) {
		if m.Terminal() {
			continue
		}
		switch {
		case m.AdoptedAt > cursor && st.AdoptedFor(m, l.ID):
			evs = append(evs, core.Event{
				Serial: m.AdoptedAt, TS: m.SentAt, Type: "message.adopted", Agent: m.AdoptedFrom, To: l.ID,
				Data: map[string]any{
					"msg_serial": m.Serial, "msg_type": m.Type, "priority": m.EffectivePriority(), "from": m.From, "resynced": true,
				},
			})
		case m.Serial > cursor:
			evs = append(evs, core.Event{
				Serial: m.Serial, TS: m.SentAt, Type: "message.sent", Agent: m.From, To: l.ID,
				Data: map[string]any{
					"msg_serial": m.Serial, "msg_type": m.Type, "priority": m.EffectivePriority(), "resynced": true,
				},
			})
		}
	}
	for _, m := range st.MailFrom(l.ID) {
		inherited := l.CreatedSerial > 0 && m.Serial < l.CreatedSerial && !core.MergedSenderOwns(m, l)
		if m.From != l.ID || inherited || m.VerdictSerial() <= cursor {
			continue
		}
		switch m.State {
		case core.MsgStateAnswered, core.MsgStateApproved, core.MsgStateDenied, core.MsgStateDeclined,
			core.MsgStateDone, core.MsgStateExpiredSilent, core.MsgStateExpiredDormant, core.MsgStateExpiredDead:
			evs = append(evs, core.Event{
				Serial: m.VerdictSerial(), TS: m.TerminalAt, Type: "message." + m.State, Agent: m.To, To: l.ID,
				Data: map[string]any{"msg_serial": m.Serial, "resynced": true},
			})
		}
	}
	sort.Slice(evs, func(i, j int) bool { return evs[i].Serial < evs[j].Serial })
	return evs
}

// StreamStanding is core.StreamStanding asked of the live state: whether a
// stream's token still names an agent, and whether that agent still holds
// the session the stream serves. Uncharged and unlogged, because it is
// asked on a stream's behalf, not the agent's.
func (e *Engine) StreamStanding(ctx context.Context, token, session string) (live, held bool) {
	res, err := e.query(ctx, func() core.Result {
		live, held := e.state.StreamStanding(token, session)
		return core.Result{"live": live, "held": held}
	})
	if err != nil {
		return false, false
	}
	live, _ = res["live"].(bool)
	held, _ = res["held"].(bool)
	return live, held
}

// WakeDigestFor is what a wake notice for this agent says: the same digest the
// socket route sends, for a subscriber that is going to deliver it itself.
//
// NON-CONSUMING, WHICH IS THE WHOLE REASON THIS EXISTS. The obvious way for a
// bridge to find out what arrived is to call inbox or hook_poll, and both MARK
// MAIL DELIVERED. A bridge that polls and then fails to write to its session
// has spent a delivery nobody saw, which is the exact class of silent loss this
// project keeps paying for. So the daemon computes the digest on the way out
// and the bridge sends what it is handed: one read, no cursor moved, no second
// round trip, and nothing owed if the write fails.
//
// Authenticated by the agent's token and NOT rate limited, like StreamStanding
// alongside it. The digest quotes message bodies, so the token is load-bearing;
// spending an agent's call budget on the daemon's own notification path is not,
// and would make a busy mailbox stop describing itself.
func (e *Engine) WakeDigestFor(ctx context.Context, token, from, kind string) (string, error) {
	res, err := e.query(ctx, func() core.Result {
		l := e.credentialAgent(token)
		if l == nil {
			return core.Result{"error": core.ErrBadToken}
		}
		return core.Result{"digest": e.socketDigest(l, time.Now())}
	})
	if err != nil {
		return "", err
	}
	if _, bad := res["error"]; bad {
		return "", core.ErrBadToken
	}
	digest, _ := res["digest"].(string)
	return digest, nil
}

// FreshWakeDigestFor is an uncharged, non-consuming read immediately before a
// bridge's socket write. Check the credential and binding in the SAME snapshot
// as the digest: local subscription pointers are not authorization evidence.
func (e *Engine) FreshWakeDigestFor(ctx context.Context, token, session string) (string, error) {
	res, err := e.query(ctx, func() core.Result {
		l := e.credentialAgent(token)
		if l == nil {
			return core.Result{"error": core.ErrBadToken}
		}
		if !e.socketSessionCurrent(ctx, l, session) {
			return core.Result{"digest": ""}
		}
		return core.Result{"digest": e.socketDigest(l, time.Now())}
	})
	if err != nil {
		return "", err
	}
	if _, bad := res["error"]; bad {
		return "", core.ErrBadToken
	}
	digest, _ := res["digest"].(string)
	return digest, nil
}

// SetRateTokens sets an agent's remaining rate budget. A test knob, like
// SetRingCap: the bucket refills at rateOpsPerSec, so a test that needs "one
// call left" cannot get there by making calls and staying there.
func (e *Engine) SetRateTokens(ctx context.Context, agentID string, n float64) error {
	_, err := e.query(ctx, func() core.Result {
		e.buckets[agentID] = &bucket{tokens: n, last: time.Now()}
		return core.Result{}
	})
	return err
}

// AwaitEvents long-polls until an event after serial matches, or timeout.
func (e *Engine) AwaitEvents(
	ctx context.Context, token string, serial uint64, timeout time.Duration, all bool,
) (core.Result, error) {
	if timeout <= 0 || timeout > 60*time.Second {
		timeout = 60 * time.Second
	}
	ch := make(chan []core.Event, 1)
	// self names the caller in the result, so a watcher can tell mail TO it
	// from mail it sent: both are visible to it (visibleTo). Additive.
	var self string
	res, err := e.query(ctx, func() core.Result {
		now := time.Now()
		agent := ""
		if !all {
			l, errRes := e.authObserve(token, now)
			if errRes != nil {
				return errRes
			}
			agent = l.ID
			self = l.ID
		}
		serial = clampCursor(serial, e.ringFloor())
		if floor := e.ringFloor(); serial+1 < floor {
			return core.Result{"error": errCursorTooOld(floor)}
		}
		if evs := e.eventsSince(serial, agent, all); len(evs) > 0 {
			return core.Result{"events": evs, "serial": e.state.Serial, "agent": agent}
		}
		e.watch = append(e.watch, waiter{
			since: serial, agent: agent, all: all, ch: ch, expires: now.Add(timeout),
		})
		return core.Result{"parked": true}
	})
	if err != nil {
		return nil, err
	}
	if _, parked := res["parked"]; !parked {
		return res, nil
	}
	select {
	case evs := <-ch:
		return core.Result{"events": evs, "serial": maxSerial(evs, serial), "agent": self}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Inbox returns the caller's mailbox (non-terminal + unconsumed terminal,
// decrypted) and marks pending mail delivered via a ledgered op.
func (e *Engine) Inbox(ctx context.Context, token string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		now := time.Now()
		l, errRes := e.authRead(ctx, token, now)
		if errRes != nil {
			return errRes
		}
		e.markDelivered(l, now)
		mail := e.state.Inbox(l.ID)
		for i, m := range mail {
			if m.ClaudeRelaySession != "" {
				mail[i] = e.queueMessageView(m)
			}
		}
		res := core.Result{
			"messages": mail, "serial": e.state.Serial,
			"truncated_before_serial": l.TruncatedBefore,
			"announcements":           e.state.UnackedFor(l.ID),
		}
		// The same mail under both names, because the two tools that return it
		// disagreed about what to call it, and each used the OTHER one's name.
		//
		// inbox returned `messages`; check_in returned `inbox`. So an agent that
		// called the inbox tool and read the inbox key got an empty list while its
		// mail sat one key away, and nothing anywhere said so. Cost a debugging
		// cycle to find from the outside, on a day spent fixing ways mail goes
		// missing; an agent would have read it as "no mail" and moved on.
		//
		// Aliased rather than renamed: `messages` is what the tool has always
		// returned and something will be reading it.
		res["inbox"] = mail
		res["task_queue"] = e.taskQueueView(l.ID)
		res["owes"] = e.owedSerials(l.ID, now)
		res["owed_work"] = e.owedWorkView(l.ID, now)
		// BOTH READ PATHS, or this is a fix to one of two doors again.
		//
		// check_in carries the same key from the fold. An agent that recovers
		// context with check_in and one that polls inbox must not disagree about
		// whether the sender of a message can be answered: that is exactly the
		// shape of the `messages` / `inbox` split three lines up, which cost a
		// debugging cycle because each tool used the other's name.
		if gone := e.state.UnanswerableSenders(mail); len(gone) > 0 {
			res["unanswerable_senders"] = gone
		}
		// Generic situational notices remain visible until check_in, except a
		// rendered contact alert, which this authenticated read consumes. Outcomes
		// and recipient reviews are different: only their fully quoted prefix
		// is durably read here; an omitted or partial body remains unread.
		pending, readErr := e.pullUpdates(l, now)
		if readErr != nil {
			return core.Result{"error": readErr}
		}
		if restart, err := e.readAppRestart(token, now); err != nil {
			return core.Result{"error": err}
		} else if restart != "" {
			pending = append(pending, restart)
		}
		if len(pending) > 0 {
			res["agent_updates"] = pending
		}
		res["serial"] = e.state.Serial
		e.presentAnnouncementView(l, res)
		return res
	})
}

// SpaceRead returns an agent's announcement history to one of its members.
//
// A read, not an op: it changes nothing, and in particular it does not acknowledge
// anything. Reading what an agent has said and accepting an obligation it placed on
// you are separate acts, and collapsing them would let a context-recovery read
// silently discharge an ack the agent never accounted for.
func (e *Engine) SpaceRead(ctx context.Context, token, agent string, limit int) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		l, errRes := e.authRead(ctx, token, time.Now())
		if errRes != nil {
			return errRes
		}
		ch, err := e.state.ReaderChannel(l, agent)
		if err != nil {
			// Hand the error to the loop, which turns res["error"] into a real
			// Go error: do NOT flatten it into a payload here.
			//
			// This built {code, message, hint} by hand and returned no error, so
			// the MCP layer never set isError: "not a member of this agent" and
			// "that agent does not exist" arrived as SUCCESSFUL tool calls
			// carrying a refusal in their text. A client that trusts the
			// protocol's own error signal, which is the point of having one,
			// reads that as an agent snapshot and skips the hint telling it to
			// join or subscribe.
			//
			// The payload the caller sees is unchanged: callTool unpacks a
			// core.Error into exactly those three fields. The only difference is
			// that the failure is now marked as one.
			return core.Result{"error": err}
		}
		res := core.Result{
			"agent_id": ch.ID, "topic": ch.Topic, "members": len(ch.Members),
			"announcements": e.state.SpaceHistory(ch, l.ID, limit),
			// Posts are here because this is the only place they can be read.
			// The agent.post event carries metadata only (SPEC §10), so without
			// this a remark was write-only: delivered once to whoever happened
			// to be polling, and unreachable to everyone else forever.
			"posts": e.state.PostHistory(ch, limit),
		}
		// The coordination key goes to MEMBERS only. An agent that lost its
		// context lost the key with it, and a key it cannot recover is a key it
		// stops declaring, which quietly returns the fleet to guessing. But a
		// subscriber is not a member: it watches the agent without holding the
		// key, and handing it one would let it claim a membership it does not
		// have.
		if _, member := ch.Members[l.ID]; member || e.state.SpeaksFor(ch, l.ID) != "" {
			res["key"] = ch.Key
		} else {
			res["subscribed"] = true
		}
		e.presentAnnouncementView(l, res)
		return res
	})
}

// unreadableMail is why read_mail refused a serial, and it exists to say what
// the serial IS rather than that it is not the caller's.
//
// An ANNOUNCEMENT serial is the overwhelmingly likely mistake, because the
// wake nudge hands the agent a serial and says to go read it, and a serial in
// hand makes read_mail the obvious call. Answering "no message N addressed to
// you" for a thing that plainly exists is the failure this codebase keeps
// producing: a confident, specific and false statement, from which the only
// reasonable conclusion is that the announcement was withdrawn. A reviewing
// agent reached exactly that conclusion and messaged a human.
//
// SOMEBODY ELSE'S message is the same shape one branch over, and got the same
// false answer until #36: it now names the two ids, which every roster shows,
// and never the body. `theirs` is false for an inherited serial, one below the
// caller's own creation, which keeps the watermark wording: there the message
// may well have been addressed to this id under a previous occupant, and
// naming the parties would tell a replacement that its name had a predecessor.
func (e *Engine) unreadableMail(serial uint64, m *core.Message, theirs bool, truncatedBefore uint64) *core.Error {
	if an, isAnnounce := e.state.Announcements[serial]; isAnnounce {
		return core.ErrWrongKind(serial, an.Space)
	}
	if theirs {
		return core.ErrNotYourMessage(serial, m.From, m.To)
	}
	return core.ErrNoMessage(serial, truncatedBefore)
}

// GetMessage returns one full message for its sender or recipient (SPEC §8).
func (e *Engine) GetMessage(ctx context.Context, token string, serial uint64) (core.Result, error) {
	return e.ReadMail(ctx, token, serial, true)
}

// ReadMail has the same durable read effects as GetMessage. Unless includeBody
// is set, a sender clearing unread outcomes receives those units without its
// original envelope. Incoming mail and reads with no unread outcomes stay full.
func (e *Engine) ReadMail(ctx context.Context, token string, serial uint64, includeBody bool) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		now := time.Now()
		l, errRes := e.authRead(ctx, token, now)
		if errRes != nil {
			return errRes
		}
		m, ok := e.state.Messages[serial]
		// THE WATERMARK APPLIES HERE TOO, and enforcing it in one place was not
		// enforcing it.
		//
		// An id is derived from the name, so a name that comes back reuses the
		// id, and mail can outlive the row it was addressed to. A new agent is
		// given a watermark past that mail, and Inbox honours it: this did not,
		// authorising on the reused id alone. So the replacement could not SEE
		// the previous occupant's mail and could still read its body by serial,
		// which is the whole of what the watermark was protecting. Outbound mail
		// the predecessor sent was readable the same way.
		//
		// A serial below the watermark belongs to whoever held this id before,
		// and is refused for the same reason a stranger's is. Found by the
		// pre-release review, one round after the enumeration half shipped with
		// a changelog entry claiming the privacy.
		//
		// CREATED-BEFORE-ME, which covers both directions where the watermark
		// covers one. TruncatedBefore is built from mail addressed TO the id, so
		// it hides the predecessor's inbox and leaves what the predecessor SENT
		// readable: `m.From == l.ID` matches on the reused id and hands over the
		// other half of somebody else's conversation. A message older than this
		// agent's own creation was never its mail, in either direction.
		//
		// Zero for agents registered before this field existed, which reads as
		// no filtering and preserves exactly what those boards did. A reattach
		// keeps its original CreatedSerial, so an agent coming back still reads
		// its own history.
		// ADOPTED IS NOT INHERITED. An heir that took an abandoned mailbox
		// received messages older than itself on purpose, by an authorised op
		// that recorded the source on each one; inbox showed them and the wake
		// nudge pointed here, and this refused every one with E_NO_MESSAGE.
		// Found by the pre-release review.
		// AND ONLY FOR THE HEIR. The adoption authorised the recipient's
		// recovery; a replacement registered under the old SENDER's name
		// matches m.From and is younger than the message, and the first
		// version of this exemption let it read the old body and answer by
		// serial. Found by the pre-release review, round two.
		//
		// GUARDED ON ok FIRST. This hoisted m.AdoptedFrom out of the short-circuit
		// below and dereferenced a message that was not there: read_mail on a
		// serial that does not exist, the most ordinary call in the protocol,
		// segfaulted the daemon. The test for the exemption read only messages
		// that existed and never ran this branch; the space e2e reads a missing
		// serial and found it in one run.
		allowed, inherited := core.MessageAccess(serial, m, l)
		if !allowed {
			return core.Result{"error": e.unreadableMail(serial, m, ok && !inherited, l.TruncatedBefore)}
		}
		// Capture the exact unread prefix before noteOutcomeRead advances it.
		// This is a reply projection, never a different kind of durable read.
		updates := e.mailReadUpdates(m, l, includeBody)
		if m.To == l.ID && m.State == core.MsgStatePending {
			_, _ = e.applyAndLedger(&core.Op{Kind: core.OpMarkDelivered, MsgSerials: []uint64{serial}}, now)
		}
		// A notice that says "read_mail(N)" is answered by reading N.
		//
		// Only check_in used to clear notices, so following this one's own
		// instruction left it outstanding and the wake path repeated it on every
		// turn: "ring-demo APPROVED your request (msg 712). Read it with
		// read_mail" delivered twice, after read_mail had already returned that
		// message terminal and consumed. An instruction that does not clear when
		// obeyed teaches an agent that the channel nags, and the notification
		// channel is the one thing here that has to stay worth reading.
		//
		// AND IT SURVIVES A RESTART. Notices are ephemeral and rebuilt from
		// replayable state, and this clearing alone wrote nothing replayable:
		// the rebuild asked whether the asker's awareness watermark had passed
		// the verdict, and read_mail does not move that watermark, so a daemon
		// restarted after the agent read its mail handed the same notice back
		// once. So the SENDER reading a verdict is ledgered, exactly as the
		// recipient pulling a body is above, and the rebuild reads it. Only a
		// verdict: reading one's own pending question records nothing, because
		// there is no outcome to have read. Issue #76.
		e.clearNoticesFor(l.ID, serial)
		e.noteOutcomeRead(l, m, token, now)
		res := e.messageReadResult(m)
		if m.To == l.ID && m.Type == core.MsgNotify && resultFitsFYIPresentation(res) {
			if err := e.consumeFYI(l, serial, "presented", now); err != nil {
				return core.Result{"error": err}
			}
			res = e.messageReadResult(m)
		}
		// A withdrawal is an FYI to its recipient: read in full here, it is
		// read once (the operator's standing rule) and durably consumed.
		// Hook QUOTES of the reason still never consume, since they may trim
		// it. Until 2026-10-19 only ack did, while the notice said "read_mail
		// has the reason": k7-dev read both of its withdrawals, every daemon
		// restart rebuilt them from the ledger, and its Stop hook blocked every
		// turn on them.
		if m.To == l.ID && m.State == core.MsgStateWithdrawn && !m.Consumed && e.withdrawalReceiptBelongs(m) {
			if _, err := e.applyAndLedger(&core.Op{Kind: core.OpAckMessage, Token: token, MsgSerial: serial}, now); err != nil {
				return core.Result{"error": err}
			}
			res = e.messageReadResult(m)
		}
		out := e.projectMailRead(m, res, updates, now)
		e.decorateFailedWakeRead(out, l, m, now)
		e.decorateContactReceipt(out, l, m)
		return out
	})
}

func (e *Engine) messageReadResult(m *core.Message) core.Result {
	res := core.Result{"message": e.queueMessageView(m), "serial": e.state.Serial}
	if m.State == core.MsgStateWithdrawn {
		res["outstanding"] = "sender withdrew this request; no work is owed"
	}
	if m.Owed(time.Now()) {
		res["outstanding"] = "recipient has accepted this work and has not reported done; " + owedCall(m)
	}
	if m.State == core.MsgStateQueued {
		res["queue_position"] = e.state.QueuePosition(m)
		res["priority"] = m.EffectivePriority()
		overdue := queueOverdue(m, time.Now())
		res["overdue"], res["overdue_s"] = overdue > 0, overdue.Seconds()
	}
	if len(m.Milestones) > 0 {
		res["milestone_reviews"] = m.MilestoneReviews()
	}
	if m.To == e.humanIdentityLocked() {
		res["human_delivery"] = e.deliveryForHuman(m)
	}
	return res
}

// noteOutcomeRead ledgers that the SENDER has read a verdict on its own
// message, once. See the comment at its call site and issue #76.
func (e *Engine) noteOutcomeRead(l *core.Agent, m *core.Message, token string, now time.Time) {
	if m.To == l.ID && m.From != l.ID && m.LatestReviewSerial() > m.ReviewReadAt {
		_, _ = e.applyAndLedger(&core.Op{
			Kind: core.OpOutcomeRead, Token: token,
			MsgSerial: m.Serial, OutcomeThroughSerial: m.LatestReviewSerial(),
		}, now)
	}
	if m.From != l.ID || !m.Terminal() || !m.HasUnreadOutcome() {
		return
	}
	_, _ = e.applyAndLedger(&core.Op{
		Kind: core.OpOutcomeRead, Token: token,
		MsgSerial: m.Serial, OutcomeThroughSerial: m.LatestOutcomeSerial(),
	}, now)
}

// pendingFor is the mail this agent has just been shown and not yet been
// recorded as having received.
//
// It honours the agent's watermark, which the loop it replaces did not, and
// this is the reading of the watermark that matters most: "delivered" is what
// the SENDER is told. Mail below the watermark was addressed to a previous
// occupant of this name, so it is not in the inbox this agent just read.
// Marking it delivered told the sender their message had reached somebody who
// had not seen it and never would, which is worse than not delivering it: it
// removes the one signal that would have made them ask.
//
// Split from markDelivered so it can be tested. An exported wrapper on a
// zero-value Engine sends on a nil channel and blocks forever rather than
// failing, so a decision only reachable through one is effectively untested.
// See AGENTS.md.
func pendingFor(st *core.State, l *core.Agent) []uint64 {
	var serials []uint64
	for _, m := range st.MailTo(l.ID) {
		// The same exemption Inbox applies, or inbox hands over a body whose
		// state stays pending and the sender never gets its receipt. Found by
		// the pre-release review, round four.
		if m.To == l.ID && (m.Serial >= l.TruncatedBefore || st.AdoptedFor(m, l.ID)) && m.State == core.MsgStatePending {
			serials = append(serials, m.Serial)
		}
	}
	return serials
}

// markDelivered ledgers pending→delivered for the agent's mailbox.
func (e *Engine) markDelivered(l *core.Agent, now time.Time) {
	serials := pendingFor(e.state, l)
	if len(serials) > 0 {
		_, _ = e.applyAndLedger(&core.Op{Kind: core.OpMarkDelivered, MsgSerials: serials}, now)
	}
}

// NodeID is this daemon's stable identity, the one already published on the
// board as `node`.
//
// Read WITHOUT the writer loop, deliberately. It is written once at NewState
// and never again, so a query() round trip would be a queue hop for a constant,
// on a path that runs at every registration. The board's own `node` field goes
// through the loop only because everything around it does.
//
// The MCP surface uses it as the host id for any caller that reached this
// daemon over loopback, which is evidence rather than a claim: nothing off this
// machine can reach loopback. See core.AgentInfo.HostID.
func (e *Engine) NodeID() string {
	if e.state == nil {
		return ""
	}
	return e.state.NodeID
}

// SetHostID names the computer this daemon runs on the way the fleet's
// address plane names it: Supgang's node id, when this machine is a Supgang
// member. Called once at boot, before the server is up.
//
// Two identities for one computer was the defect docs/NETWORK.md §2 named:
// a hub stamped its own agents with the ledger's node id while a bridge on
// another machine asserted the Supgang id, so the same computer answered to
// two names and its own agents looked remote to a bridge that knew it by the
// other one. One identity, the address plane's, wherever it is known.
func (e *Engine) SetHostID(id string) { e.hostID = strings.TrimSpace(id) }

// SetHostAliases records the ids this computer used to answer to, so a
// caller still asserting one of them is understood to be here.
//
// The transition is real and one-way: a machine that ran Dibs before it
// joined Supgang has rows, claims and long-lived bridges carrying the id it
// minted, and adopting the fleet id at the next daemon start renamed the
// machine under all of them. The fold reads two ids as two machines, so its
// own agents read as remote and two of them could take an exclusive claim
// on one path. An alias is not a second identity: nothing is ever stamped
// with one. It is only recognised, at ingress, and replaced with the
// current id before the op is admitted, so the ledger records one machine.
// Called before the engine serves, like SetHostID. Round thirty-five of the
// pre-release review.
func (e *Engine) SetHostAliases(ids ...string) {
	e.hostAliases = nil
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || id == e.hostID {
			continue
		}
		if e.hostAliases == nil {
			e.hostAliases = map[string]bool{}
		}
		e.hostAliases[id] = true
	}
}

// SetDepartedHosts records physical host identities left behind by a hub
// relocation. Configure it before serving, together with SetHostAliases.
func (e *Engine) SetDepartedHosts(ids ...string) {
	e.departedHosts = nil
	if len(ids) == 0 {
		return
	}
	e.departedHosts = make(map[string]bool, len(ids))
	for _, id := range ids {
		e.departedHosts[id] = true
	}
}

// canonicalHost maps an id this machine used to answer to onto the one it
// answers to now; anything else is returned unchanged.
func (e *Engine) canonicalHost(id string) string {
	if id == "" || e.departedHosts[id] || !e.hostAliases[id] {
		return id
	}
	return e.HostID()
}

// HostID is which computer this daemon is on, for stamping a loopback caller
// and for telling a remote agent from a local one: Supgang's node id when
// set, else the ledger's node id, as it always was.
func (e *Engine) HostID() string {
	if e.hostID != "" {
		return e.hostID
	}
	return e.NodeID()
}

// Board returns the public snapshot with read-time presentation annotations
// for contact, process liveness, and observed turn activity.
func (e *Engine) Board(ctx context.Context) (core.Result, error) {
	return e.query(ctx, func() core.Result { return e.decoratedBoard() })
}

func (e *Engine) decoratedBoard() core.Result {
	b := e.state.Board()
	e.decorateFolderAccess(b)
	e.decorateReconnectPending(b)
	b["daemon_build"] = build.Version
	e.decorateToolCatalogs(b)
	e.decorateBridgeBuildDrift(b)
	e.decorateContactAlerts(core.Result(b))
	if contact := e.state.ColdClaudeContact; contact != nil {
		if view := e.claudeColdView(contact, time.Now()); len(view.Seats) != 0 {
			b["claude_cold_contact"] = view
		}
	}
	if names := e.configuredNameView(); len(names) > 0 {
		b["configured_name_addresses"] = names
	}
	e.labelBoardHosts(b, hostdisplay.Current().Name)
	e.decorateBoardSocketBindings(b)
	// The identity this daemon stamps its own machine's agents with, beside
	// the ledger's node: doctor compares it with what Supgang says the
	// machine is now, and a daemon started before the machine joined a hive
	// is told to restart rather than left answering to two names.
	b["host_id"] = e.HostID()
	human := e.humanIdentityLocked()
	agents, _ := b["agents"].([]map[string]any)
	for _, lm := range agents {
		id, _ := lm["id"].(string)
		l := e.state.Agents[id]
		if l == nil {
			continue
		}
		e.decorateAgentNames(lm, id)
		e.decorateSessionDetail(lm, l)
		// THE SAME ANSWER THE SWEEP AND THE REMINDER USE. This row read two of
		// the three clocks, so a board could show a fresh last_seen beside a
		// dormant status and a reminder saying nobody had been in touch for
		// hours, all true of different clocks. See lastEvidenceOf.
		lm["last_seen"], lm["seen_source"] = e.lastEvidenceWithSource(l)
		lm["status"] = l.Status
		// HOW IT IS REACHED, when that is going wrong. A worker read `active`
		// on the board while every wake for it failed; see wakefail.go.
		e.decorateWakeStatus(lm, l)
		// Coordination work comes from declarations and observed activity.
		// Registration and current-turn evidence have their own fields.
		lm["work"] = e.workStateOf(l)
		e.decorateDeclarationAges(lm, l, time.Now())
		// Requests it approved and has not reported done: obligations.go.
		if owes := e.owedSerials(l.ID, time.Now()); len(owes) > 0 {
			lm["owes"] = owes
		}
		if q := e.taskQueueView(l.ID); len(q) > 0 {
			lm["task_queue"] = q
			lm["queued"] = len(q)
		}
		// Which row is the person.
		//
		// An agent that wants to reach the operator had no reliable way to find
		// them: the human is an ordinary agent named after the OS user, so
		// picking them out meant matching on a description string. Marked here
		// rather than in the fold because who is at the keyboard is derived,
		// non-replayable state: it is minted by a presence check and belongs to
		// this daemon's run, not to the ledger.
		if human != "" && id == human {
			lm["human"] = true
		}
		// Probed only where the pid means something. The same rule as the
		// sweep, and for the same reason: this asks THIS kernel about a number
		// that, for a remote agent, belongs to a process on another machine. It
		// would report a healthy remote agent as dead, or as alive on evidence
		// about an unrelated local process.
		if l.PID != 0 && e.prober != nil && e.ownsHost(l) {
			lm["proc_alive"] = e.prober.Alive(l.PID) || e.sessionMovedProcess(l)
		}
		// WHETHER A COMMAND COULD RESUME THIS AGENT, without saying what to
		// resume. The explicit session detail carries its current id; this bit is what a
		// health check needs, and it needs it because harness alone is not
		// enough: `wakeRoute` refuses the exec path when the agent holds no
		// UUID-shaped thread, so an agent whose harness HAS a [wake.exec] entry
		// can still be unreachable. Reporting it as covered would be the same
		// optimism as counting configured commands and calling it coverage.
		if threadIDOf(l) != "" {
			lm["resumable"] = true
		}
	}
	e.decorateBoardQueueWakes(b, time.Now())
	e.decorateBoardTurns(b)
	return core.Result(b)
}

// AllMessages is the human admin surface (decrypted).
func (e *Engine) AllMessages(ctx context.Context) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		out := make([]*core.Message, 0, len(e.state.Messages))
		media := make(map[uint64][]MediaInfo)
		for _, m := range e.state.Messages {
			out = append(out, e.queueMessageView(m))
			if len(m.Attachments) > 0 {
				media[m.Serial] = e.mediaOfLocked(m)
			}
		}
		// Announcement bodies ride WITH the mail, and for the same reason.
		//
		// The board payload used to carry them, until it turned out Board() is
		// what check_in returns to every agent on every activation, so every
		// announcement in every space was going to agents that had joined none
		// of them. Stripping it there was right. What it left behind was an
		// operator transcript that renders the sender and the acknowledgement
		// state with an empty space where the text goes, above a comment
		// promising "bodies, not a count", which is the whole reason a human
		// joins a space. Found by the pre-release review.
		//
		// This route is the one that already solves this problem for mail: it
		// needs the page key, which is kept in localStorage and is therefore
		// port-scoped, so unlike the session cookie it is not handed to every
		// local service the operator visits.
		said := make([]core.Result, 0, len(e.state.Announcements))
		for _, a := range e.state.Announcements {
			said = append(said, core.Result{
				"serial": a.Serial, "space": a.Space, "from": a.From, "body": a.Body,
			})
		}
		return core.Result{"messages": out, "announcements": said, "media": media}
	})
}

// Subscribe attaches an SSE stream fed from serial onward.
func (e *Engine) Subscribe(since uint64) (<-chan core.Event, func()) {
	sub, cancel := e.SubscribeTracked(since)
	return sub.C, cancel
}

// Subscription is a live event channel that knows when it dropped something.
type Subscription struct {
	C    <-chan core.Event
	lost *atomic.Bool
}

// Lost reports whether an event for this subscription was dropped since the
// last call, and clears the mark: the reader that sees true refills from the
// ring (EventsSince) rather than trusting the channel to have been complete.
func (s *Subscription) Lost() bool { return s.lost.Swap(false) }

// MarkLost records a drop as the loop would. A test knob, like SetRingCap:
// the loop drops only when the channel is full, and a test of what a reader
// does about a loss should not have to fill 256 slots to say one happened.
func (s *Subscription) MarkLost() { s.lost.Store(true) }

// SubscribeTracked is Subscribe with the drop mark exposed. The channel holds
// 256 events and the loop drops rather than blocks when it is full (see the
// subscribe case in Run); a reader that writes slowly, a resumed subscription
// replaying its gap before it drains, cannot tell a quiet fleet from a full
// buffer without this.
func (e *Engine) SubscribeTracked(since uint64) (*Subscription, func()) {
	ch := make(chan core.Event, 256)
	lost := new(atomic.Bool)
	select {
	case e.subs <- subReq{ch: ch, since: since, lost: lost}:
	case <-e.stopping:
		close(ch)
	}
	return &Subscription{C: ch, lost: lost}, func() {
		select {
		case e.unsubs <- ch:
		case <-e.stopping:
		}
	}
}

func maxSerial(evs []core.Event, fallback uint64) uint64 {
	m := fallback
	for _, ev := range evs {
		if ev.Serial > m {
			m = ev.Serial
		}
	}
	return m
}

// EventsFrom is the refill's read: every event from serial cursor onward,
// cursor's own serial INCLUDED, board and inbox both, uncharged. A stream
// that dropped part of a serial re-reads that serial, so the position is
// inclusive, unlike EventsSince's "seen up to".
//
// It does NOT treat a cursor as the "0 means the whole ring" convenience
// EventsSince offers a blind first caller: the refill holds a genuine
// position, and a position the ring has already passed is E_CURSOR_TOO_OLD,
// so the caller resyncs from the mail. The old refill reached this by
// decrementing its position and calling EventsSince, which turned a lost
// cursor of 1 into a 0 the clamp read as "give me the whole ring": the
// too-old signal was suppressed and a first serial that left the ring took
// its unread mail with it silently. Found by the pre-release review, round
// sixty-one.
func (e *Engine) EventsFrom(ctx context.Context, cursor uint64) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if floor := e.ringFloor(); cursor < floor {
			return core.Result{"error": errCursorTooOld(floor)}
		}
		// eventsSince returns serial strictly greater than its argument, so a
		// cursor of X reads from X-1 to include X itself.
		from := uint64(0)
		if cursor > 0 {
			from = cursor - 1
		}
		return core.Result{"events": e.eventsSince(from, "", true), "serial": e.state.Serial}
	})
}

// clampCursor treats 0 as "from wherever the ring starts".
//
// 0 is the only cursor an agent can pick without having seen the board first,
// it is the obvious "give me everything" value, and every agent reaches for it.
// Erroring on it means the first call an agent makes is the one that fails, and
// the error is about ring-buffer internals it has no way to know. A real lost
// cursor (a stale non-zero serial) still errors, because there the agent DID
// have a position and genuinely missed events; that distinction is worth
// keeping.
func clampCursor(serial, floor uint64) uint64 {
	if serial == 0 && floor > 0 {
		return floor - 1
	}
	return serial
}

func errCursorTooOld(floor uint64) error {
	return core.ErrCursorTooOld(floor)
}

// CallerIsKnown reports whether this token resolves to an agent on the board.
//
// Separate from CallerName because that one ANSWERS for an unknown token, with
// "an unidentified caller", which is right for a log line and wrong for an
// authorisation decision. human_unlock used it and raised a system sheet
// naming that phrase: SECURITY.md says the requester is resolved "from the
// authenticated token", and nothing authenticated it. Found by the pre-release
// review.
func (e *Engine) CallerIsKnown(ctx context.Context, token string) bool {
	res, err := e.query(ctx, func() core.Result {
		return core.Result{"known": e.credentialAgent(token) != nil}
	})
	if err != nil {
		return false
	}
	known, _ := res["known"].(bool)
	return known
}

// CallerName is a display name for whoever holds this token, for a prompt that
// has to say WHO is asking.
//
// Read through the loop, like every other caller-facing read here. Returns a
// blunt placeholder rather than an error, because the only consumer is a
// sentence shown to a person and "an unidentified caller" is both true and the
// more alarming thing to read, which is the right direction for a prompt about
// handing over an identity.
func (e *Engine) CallerName(ctx context.Context, token string) string {
	res, err := e.query(ctx, func() core.Result {
		l := e.credentialAgent(token)
		if l == nil {
			return core.Result{}
		}
		name := l.Name
		if name == "" {
			name = l.ID
		}
		return core.Result{"name": name, "id": l.ID}
	})
	if err != nil {
		return "an unidentified caller"
	}
	name, _ := res["name"].(string)
	id, _ := res["id"].(string)
	switch {
	case name == "":
		return "an unidentified caller"
	case id != "" && id != name:
		return name + " (" + id + ")"
	default:
		return name
	}
}

// HasCoordinator answers whether any agent holds the coordinator role.
//
// Read THROUGH the loop, which is the whole reason it exists. Startup called
// core.State.HasCoordinator directly on the state it had just handed the
// engine, and that method iterates State.Agents while the writer mutates it:
// the reachability goroutine started a few lines above can register the `dibs`
// agent at the same moment, and a concurrent map iteration and write terminates
// the process. On a board with rows in it and a machine that cannot notify,
// that is a daemon which dies during boot. Found by a pre-release review.
func (e *Engine) HasCoordinator(ctx context.Context) bool {
	res, err := e.query(ctx, func() core.Result {
		return core.Result{"has": e.state.HasCoordinator()}
	})
	if err != nil {
		// Offering a claim nobody needs is harmless; withholding one that is
		// needed leaves a board no agent can administer. Fail toward offering.
		return false
	}
	has, _ := res["has"].(bool)
	return has
}

// holdersOfPath names every agent holding a claim on exactly this path,
// with the machine each is on, sorted.
//
// A FUNCTION OF THE STATE, not a method that fetches it: its caller is
// exec, which already runs on the writer loop, and an e.query from there
// sends on the channel that loop is reading. That is a hang rather than a
// failure, which is the trap AGENTS.md names, and it cost this test ten
// minutes of wall clock before the stack made it obvious.
//
// The answer is for a refusal message, which is why it carries the host:
// "two agents hold this" reads as a contradiction until you can see that
// they are two computers.
func holdersOfPath(st *core.State, p string) []string {
	var out []string
	for _, c := range st.Claims {
		if c.Path != p {
			continue
		}
		who := c.Agent
		if c.Host != "" {
			who += " (on " + c.Host + ")"
		}
		out = append(out, who)
	}
	sort.Strings(out)
	return out
}

type fanoutKey struct{}

// withPrepaidFanout marks every op submitted under ctx as already paid for.
// Unexported, so only the engine's own fan-outs can set it.
func withPrepaidFanout(ctx context.Context) context.Context {
	return context.WithValue(ctx, fanoutKey{}, true)
}

func fanoutPrepaid(ctx context.Context) bool {
	paid, _ := ctx.Value(fanoutKey{}).(bool)
	return paid
}

func (e *Engine) decorateSessionDetail(row map[string]any, a *core.Agent) {
	if a.Agent == nil || a.Agent.Surface != "chatgpt-app" {
		return
	}
	if sessions, ok := row["sessions"].(map[string]any); ok {
		sessions["app_thread"] = threadIDOf(a)
	}
}
