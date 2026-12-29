// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// A socket offer is a transport reservation, with no receipt from the harness.
// Its successful write deduplicates the offered bytes only. Hooks and explicit
// reads record presentation for the items in their own output.
type socketOffer struct {
	id, session         string
	at                  time.Time
	written             bool
	pastTurnBoundary    bool
	mail, announcements []string
	notices             []string
	prompt              *socketPromptEvidence
	promptMail          []socketPromptMail
	promptNotices       []socketPromptNotice
	created, generation uint64
	current, primary    string
}

func (e *Engine) beginSocketOffer(l *core.Agent, session string) core.Result {
	return e.beginSocketOffers([]*core.Agent{l}, session)
}

// One reservation for the whole session, including daemon fallback writers.
// A bridge holding several tokens supplies them together, so aggregation and
// reservation are atomic without granting one token another mailbox's text.
func (e *Engine) beginSocketOffers(agents []*core.Agent, session string) core.Result {
	now := time.Now()
	l := agents[0]
	key := e.socketSessionKey(l)
	if e.socketNoticeQueued(key) && !e.unqueuedCompanionCause(agents, session, now) {
		slog.Info("socket wake not written: an earlier notice is still queued in this session's turn",
			"agent", l.ID, "session_id", l.CurrentSession,
			"hint", "the hook that runs when the harness dequeues it presents every item outstanding then")
		return core.Result{"digest": ""}
	}
	if old, ok := e.socketEpochs[key]; ok {
		// A writer disappearing before settlement cannot wedge the route.
		// This is only an in-flight reservation, never a successful-write
		// cooldown. Fresh items can be offered after settlement.
		if !old.written && now.Sub(old.at) < 15*time.Second {
			return core.Result{"digest": ""}
		}
		delete(e.socketEpochs, key)
	}
	texts, presented := e.socketBatchPresentation(agents, now)
	if len(texts) == 0 {
		return core.Result{"digest": ""}
	}
	if e.socketOffers == nil {
		e.socketOffers = map[string]socketOffer{}
	}
	e.nextSocketOffer++
	id := strconv.FormatUint(e.nextSocketOffer, 10)
	if e.socketEpochs == nil {
		e.socketEpochs = map[string]socketEpoch{}
	}
	e.socketEpochs[key] = socketEpoch{id: id, at: now}
	digest := strings.Join(texts, "\n")
	proof := newSocketPromptEvidence(digest, len(presented))
	res := core.Result{"digest": digest, "offer": id}
	for agent, offer := range presented {
		row := e.state.Agents[agent]
		offer.id, offer.session, offer.at = id, session, now
		offer.prompt = proof
		offer.created, offer.generation = row.CreatedSerial, row.CredentialGeneration
		offer.current, offer.primary = row.CurrentSession, row.SessionID
		e.socketOffers[agent] = offer
	}
	e.logSocketOffer(l, now, id)
	return res
}

// socketNoticeQueued reports a notice already written into this session while
// it was mid-turn and not yet taken up. Claude Code queues a peer message
// that arrives during a turn and presents it at the next turn boundary, and
// the UserPromptSubmit hook at a new turn can present outstanding mail.
// Releasing this queue hold does not establish what reached the model.
//
// Every new item was written regardless (#419), on the reasoning that the
// harness decides what to do with mail during a turn. It does: it queues all
// of them. A session that asked the person a question and waited six hours
// for the answer had eighteen notices queued, received them in one burst
// when the person answered, and was pushed into compaction by them.
//
// The plain busy ceiling does not apply here. It exists so a lost Stop does
// not suppress wakes forever, and it cannot: a notice written to a session
// that is really idle can start a turn, whose UserPromptSubmit lifts the
// queue hold and separately presents its own bounded view. A session blocked on the person stays busy for as
// long as the person takes, which is exactly the case this is for. A Stop
// makes the session idle and restores a write per new item, so a notice the
// receiver held rather than queued cannot starve the ones after the turn.
func (e *Engine) socketNoticeQueued(key string) bool {
	if e.socketTurns[key].state != "busy" {
		return false
	}
	for who, o := range e.socketOffers {
		row := e.state.Agents[who]
		if o.written && row != nil && e.socketSessionKey(row) == key && e.socketSessionHeld(row, o.session) {
			return true
		}
	}
	return false
}

func (e *Engine) settleSocketOffer(agent, session, id string, written bool) {
	o, ok := e.socketOffers[agent]
	if !ok || o.id != id || o.session != session || o.written {
		return
	}
	l := e.state.Agents[agent]
	if !written || l == nil || !e.socketSessionHeld(l, session) {
		if l != nil && e.socketEpochs[e.socketSessionKey(l)].id == id {
			delete(e.socketEpochs, e.socketSessionKey(l))
		}
		e.releaseSocketOffer(id, written)
		return
	}
	key := e.socketSessionKey(l)
	if epoch := e.socketEpochs[key]; epoch.id == id {
		epoch.written = true
		e.socketEpochs[key] = epoch
	}
	for who, other := range e.socketOffers {
		if other.id != id {
			continue
		}
		e.settleSocketParticipant(who, key, other)
	}
}

func (e *Engine) settleSocketParticipant(who, key string, offer socketOffer) {
	row := e.state.Agents[who]
	if row == nil || !e.socketSessionHeld(row, offer.session) || e.socketSessionKey(row) != key {
		delete(e.socketOffers, who)
		return
	}
	e.noteSocketWritten(offer)
	if offer.pastTurnBoundary {
		delete(e.socketOffers, who)
		return
	}
	offer.written = true
	e.socketOffers[who] = offer
}

// A starting hook lifts the busy queue hold without confirming that the peer
// message arrived. If the write is still settling, retain its reservation so
// the eventual receipt can deduplicate the actual write.
func (e *Engine) noteSocketTurnStart(l *core.Agent, now time.Time) {
	key := e.socketSessionKey(l)
	for who, o := range e.socketOffers {
		row := e.state.Agents[who]
		if row == nil || e.socketSessionKey(row) != key || !now.After(o.at) || !e.socketSessionHeld(row, o.session) {
			continue
		}
		if o.written {
			delete(e.socketOffers, who)
		} else {
			o.pastTurnBoundary = true
			e.socketOffers[who] = o
		}
	}
}

// Delivery timing is separate from the notices themselves. check_in and
// read_mail still return every owed notice regardless of this throttle.
func (e *Engine) dueNoticeLinesBudget(
	agent string, budget *int,
) (lines, keys []string, through map[uint64]uint64) {
	keys = e.dueNoticeKeys(agent)
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	selectSocketNoticeKeys(e.outcomeGroups(agent), wanted)
	lines, through = e.presentUpdates(agent, budget, wanted)
	return lines, selectedSocketNoticeKeys(keys, wanted), through
}

func (e *Engine) dueNoticeKeys(agent string) []string {
	var keys []string
	for _, n := range e.unseenNotices(agent) {
		keys = append(keys, noticeKey(agent, n.Serial))
	}
	return keys
}

// Called only after a delivering Stop has put these exact notices in model
// text. A socket write has no receipt, and unsupported hooks deliver nothing.
func (e *Engine) markInformationalNoticesDelivered(event, agent string, keys []string) {
	if event != "Stop" && event != "SubagentStop" {
		return
	}
	shown := make(map[string]bool, len(keys))
	for _, key := range keys {
		shown[key] = true
	}
	for i := range e.notices[agent] {
		n := &e.notices[agent][i]
		if (!n.Blocking || senderWakeNotice(*n)) && shown[noticeKey(agent, n.Serial)] {
			n.Delivered = true
		}
	}
}

// Only unseen notices are eligible to wake an agent. Keep the notice itself
// for explicit reads, including reachability and delivery updates.
func (e *Engine) noticeDue(agent string, n notice) bool {
	return !routineSenderWakeReport(n) && !n.Delivered && !e.hasPresentation(agent, restartNoticeKey(agent, n))
}

func (e *Engine) markNoticePresentation(row *core.Agent, keys []string) {
	var identities []string
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	selected := e.selectNotices(row.ID, func(n notice) bool { return wanted[noticeKey(row.ID, n.Serial)] })
	for _, n := range selected {
		identities = append(identities, restartNoticeKey(row.ID, n))
	}
	e.markPresentation(row, "", identities)
}

func (e *Engine) forgetPresentation(agent string) {
	delete(e.socketOffers, agent)
	delete(e.socketFailedOffers, agent)
}

// Verdicts bypass the operator's situational-notice switch, but share the
// presentation cadence. The authenticated raw queue remains complete.
func (e *Engine) dueBlockingNotices(agent string) int {
	n := 0
	for _, x := range e.unseenNotices(agent) {
		if x.Blocking {
			n++
		}
	}
	return n
}

// SocketOfferFor is the bridge's additive write-time presentation handshake.
// Authentication and session binding are checked on the writer loop. A plain
// digest read remains non-consuming for dormant pre-upgrade bridges.
func (e *Engine) SocketOfferFor(ctx context.Context, token, session, id string, written bool) (core.Result, error) {
	return e.SocketOffersFor(ctx, []string{token}, session, id, written)
}

// SocketOffersFor atomically reserves a session's owned mailboxes. Each token
// authenticates its own text; unrelated hosts or current sessions never join.
func (e *Engine) SocketOffersFor(
	ctx context.Context, tokens []string, session, id string, written bool,
) (core.Result, error) {
	return e.SocketOffersRetryFor(ctx, tokens, session, id, written, "")
}

// SocketOffersRetryFor only reoffers a failed cohort while one of its original
// presentation identifiers remains outstanding for an authenticated participant.
func (e *Engine) SocketOffersRetryFor(
	ctx context.Context, tokens []string, session, id string, written bool, retry string,
) (core.Result, error) {
	res, err := e.query(ctx, func() core.Result {
		if !e.socketHostAuthorized(ctx, tokens) {
			return core.Result{"error": core.HostScopeError()}
		}
		e.pruneSelfWakeBindings()
		agents := e.socketAuthorizedParticipants(ctx, tokens, session)
		if len(agents) == 0 {
			if len(tokens) == 1 && e.credentialAgent(tokens[0]) == nil {
				return core.Result{"error": core.ErrBadToken}
			}
			return core.Result{"digest": ""}
		}
		if id != "" {
			for _, l := range agents {
				e.settleSocketOffer(l.ID, session, id, written)
			}
			return core.Result{"digest": ""}
		}
		if retry != "" && !e.failedOfferOutstanding(agents, session, retry) {
			return core.Result{"digest": ""}
		}
		return e.beginSocketOffers(agents, session)
	})
	if err != nil {
		return nil, err
	}
	if refused, ok := res["error"].(error); ok {
		return nil, refused
	}
	return res, nil
}

func (e *Engine) socketHostAuthorized(ctx context.Context, tokens []string) bool {
	p, scoped := HostPrincipalFrom(ctx)
	if !scoped {
		return true
	}
	for _, token := range tokens {
		if token == "" || e.state.ValidateHostPrincipal(p, token) != nil {
			return false
		}
	}
	return true
}

func (e *Engine) socketAuthorizedParticipants(ctx context.Context, tokens []string, session string) []*core.Agent {
	var agents []*core.Agent
	seen := map[string]bool{}
	for _, token := range tokens {
		l := e.credentialAgent(token)
		if l == nil || !e.socketSessionCurrent(ctx, l, session) {
			continue // a moved/revoked mailbox cannot suppress its live peers
		}
		if len(agents) > 0 && e.socketSessionKey(l) != e.socketSessionKey(agents[0]) {
			continue // never aggregate another host or current session
		}
		if !seen[l.ID] {
			seen[l.ID] = true
			agents = append(agents, l)
		}
	}
	return agents
}
