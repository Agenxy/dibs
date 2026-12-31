// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/humanask"
)

const (
	contactRetryInterval = 2 * time.Second
	contactSettleDelay   = 2 * time.Second
	contactActivityGrace = 2 * time.Minute
)

func daemonContactIngressError(op *core.Op) error {
	kind := op.Kind
	if op.ContactBinding != nil {
		kind = core.OpContactDiagnosed // scoped observations are daemon-authored as well
	}
	switch kind {
	case core.OpContactDiagnosed, core.OpContactHosted, core.OpContactJoin, core.OpMailboxFullEpisode,
		core.OpClaudeColdObserved, core.OpClaudeColdNotified, core.OpClaudeRelayNotified, core.OpClaudeRelayResolved,
		core.OpAntigravityQuotaContact, core.OpAntigravityApprovalContact, core.OpAntigravityApprovalCleared,
		core.OpCodexTurnObserved:
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "the daemon records its own contact observations",
			Hint: "call check_in to inspect the board's contact observations",
		}
	case core.OpAntigravityQuotaRetry:
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "the daemon records verified Antigravity quota retries",
			Hint: "call retry_antigravity_quota with a coordinator token",
		}
	default:
		return nil
	}
}

// Past mailbox reads establish that a seat pulled mail. They do not supply
// a session to open or a harness to look for when it stops polling.
func hasNoSessionOrHarness(l *core.Agent) bool {
	return l != nil && len(sessionsOf(l)) == 0 && wakeHarness(l) == "" && surfaceOf(l) == ""
}

// An active agent that just spoke may read mail on its own turn even when it
// has no external wake route. A finished hook overrides that recency. The
// caller refuses without scheduling; a later event may reconsider the route.
func (e *Engine) contactLooksLive(l *core.Agent) bool {
	return e.contactLooksLiveAt(l, e.lastEvidenceOf(l))
}

func (e *Engine) contactLooksLiveAt(l *core.Agent, last time.Time) bool {
	if l == nil || l.Status != core.StatusActive {
		return false
	}
	if last.IsZero() || time.Since(last) >= contactActivityGrace {
		return false
	}
	if ended := e.turnEnded[l.ID]; !ended.IsZero() && !ended.Before(last) {
		return false
	}
	return true
}

type contactLinkPlan struct {
	local, knownHost               bool
	recovery                       bool
	host, surface, harness, thread string
	appSession                     string
}

// contactNotice runs on the writer and snapshots only daemon-controlled
// metadata. Filesystem lookup for an app deep link happens later, off-loop.
func (e *Engine) contactNotice(c *core.ContactEscalation) (HumanNotice, contactLinkPlan) {
	if c.Quota != nil {
		return e.antigravityQuotaNotice(c), contactLinkPlan{}
	}
	name, sender, kind := e.agentName(c.Recipient), "an agent", "message"
	priority := ""
	if m := e.state.Messages[c.OldestSerial]; m != nil {
		sender, kind = e.agentName(m.From), m.Type
		priority = m.EffectivePriority()
	}
	if name == "" {
		name = c.Recipient
	}
	if sender == "" {
		sender = "an agent"
	}
	plan := contactLinkPlan{}
	if l := e.state.Agents[c.Recipient]; l != nil {
		plan.local = e.ownsHost(l)
		plan.recovery = e.bindingNeedsRecovery(l)
		plan.surface, plan.thread = contactSurface(l), threadIDOf(l)
		if l.Agent != nil && plan.surface == surfaceOf(l) {
			plan.harness = l.Agent.Harness
		}
		if alert, ok := e.closedClaudeBinding(l); ok {
			plan.appSession = alert.appSession
			if host := e.remoteHostOf(l); host != "" && alert.appSession != "" {
				plan.host, plan.knownHost = host, true
			}
		}
	}
	if plan.local {
		plan.host, plan.knownHost = e.HostID(), true
	}
	if c.MailboxFull {
		kind = "mailbox full"
	}
	hint := e.contactOpenHint(name, e.state.Agents[c.Recipient])
	if reason := contactReasonText(c.Reason); reason != "" {
		hint = reason + " " + hint
	}
	if c.Reason != core.ContactAntigravityApproval {
		hint = "delivery unconfirmed; " + hint
	}
	n := HumanNotice{
		Serial: c.Serial, Type: "contact", Node: e.state.NodeID, Priority: priority,
		Contact: &humanask.Contact{
			Recipient: name, Sender: sender, Kind: kind, MailboxFull: c.MailboxFull,
			Message: c.OldestSerial, Count: c.Count,
			OpenHint: hint,
		},
	}
	return n, plan
}

func enrichContactURL(n *HumanNotice, plan contactLinkPlan) {
	if n.Contact == nil || plan.recovery || !plan.knownHost || plan.thread == "" {
		return
	}
	surface := harnessenv.AppFor(plan.surface, plan.harness, plan.thread)
	var argv []string
	switch surface {
	case harnessenv.ChatGPTApp:
		argv = harnessenv.ChatGPTOpenArgv(plan.thread)
	case harnessenv.ClaudeDesktop:
		local := plan.appSession
		if local == "" && plan.local {
			local = harnessenv.ClaudeHostSession(plan.thread)
		}
		if local == "" && plan.local {
			local = harnessenv.ClaudeLocalSession(plan.thread)
		}
		argv = harnessenv.ClaudeOpenArgv(local)
		if len(argv) > 0 {
			n.Contact.OpenHint = "delivery unconfirmed; open " + n.Contact.Recipient + " in Claude Desktop, session " + local
		}
	}
	if len(argv) >= 2 && argv[0] == "/usr/bin/open" {
		n.Contact.OpenURL = argv[len(argv)-1]
		n.Contact.OpenHost = plan.host
	}
}

// scheduleContactDelivery runs on the writer. Attempts are derived and may be
// retried after a restart; only a posted receipt changes the replayable state.
func (e *Engine) scheduleContactDelivery(serial uint64) {
	c := e.state.Contacts[serial]
	if !e.outstandingHumanContact(c) {
		return
	}
	if e.contactAttempts[serial].count != 0 {
		return
	}
	e.startContactDelivery(serial)
}

func (e *Engine) startContactDelivery(serial uint64) {
	if e.contactAttempts == nil {
		e.contactAttempts = map[uint64]contactAttempt{}
	}
	rec := e.contactAttempts[serial]
	if rec.count >= 2 {
		return
	}
	rec.count++
	rec.armed = false
	rec.urgent = nil
	c := e.state.Contacts[serial]
	if c != nil && (c.Quota != nil || !highPriorityContact(e.state.Messages[c.OldestSerial])) {
		rec.urgent = make(chan struct{})
	}
	e.contactAttempts[serial] = rec
	ctx := e.deliveryContext()
	go func() {
		// A recipient that reads or answers immediately needs no human to open
		// it. Snapshot after the settle window so a burst's final count reaches
		// the one alert, rather than the first message's count.
		if rec.urgent != nil {
			timer := time.NewTimer(contactSettleDelay)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-rec.urgent:
			case <-ctx.Done():
				return
			}
		}
		n, plan, ok := e.contactSnapshot(serial)
		if !ok {
			return
		}
		enrichContactURL(&n, plan)
		if e.contactStillOutstanding(serial) {
			e.deliverContactNotice(n)
		}
	}()
}

func highPriorityContact(m *core.Message) bool {
	if m == nil {
		return false
	}
	priority := m.EffectivePriority()
	return priority == "high" || priority == "urgent"
}

func (e *Engine) contactSnapshot(serial uint64) (HumanNotice, contactLinkPlan, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n HumanNotice
	var plan contactLinkPlan
	res, err := e.query(ctx, func() core.Result {
		c := e.state.Contacts[serial]
		if !e.outstandingHumanContact(c) {
			return nil
		}
		n, plan = e.contactNotice(c)
		return core.Result{"open": true}
	})
	return n, plan, err == nil && res["open"] == true
}

func (e *Engine) contactStillOutstanding(serial uint64) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := e.query(ctx, func() core.Result {
		c := e.state.Contacts[serial]
		return core.Result{"open": e.outstandingHumanContact(c)}
	})
	return err == nil && res["open"] == true
}

func (e *Engine) outstandingHumanContact(c *core.ContactEscalation) bool {
	return c != nil && c.HostAgent == "" && c.NotifiedAt.IsZero() && c.ResolvedAt.IsZero() &&
		(c.Quota == nil || time.Now().Before(c.Quota.ResetAt)) &&
		(c.Reason != core.ContactClaudeUnavailable || !e.coveredByColdClaude(c.Recipient)) &&
		!c.MailboxFull && !hostedHeadlessly(e.state.Agents[c.Recipient]) &&
		!hasNoSessionOrHarness(e.state.Agents[c.Recipient])
}

func (e *Engine) deliverContactNotice(n HumanNotice) {
	e.setContactIssued(n.Serial, true)
	d, ask := e.routeHumanNotice(n)
	if d.Route == "relay" {
		e.remindColdClaudeOnContact()
		return
	}
	if d.Route == "none" {
		e.setContactIssued(n.Serial, false)
		e.recordDesktopDelivery(n.Serial, "failed", "no human notification route is available")
		slog.Warn("contact alert remains outstanding: no human notification route", "contact", n.Serial)
		return
	}
	e.remindColdClaudeOnContact()
	e.askHumanDesktop(n, ask)
}

// Ordinary contacts can also be the person's next delivery. They run off the
// writer, while recording the grouped reminder must run on it.
func (e *Engine) remindColdClaudeOnContact() {
	if e.wakeContext != nil {
		_, _ = e.query(e.deliveryContext(), func() core.Result {
			e.postColdClaudeContact(true)
			return nil
		})
	}
}

// A recipient's actual read/answer supersedes the need for a person to open
// that session. Runs after the source op and its events were ledgered, never
// inside publish (which would append a newer event before the older one).
func (e *Engine) resolveContactsAfter(evs []core.Event, now time.Time) {
	seen := map[uint64]bool{}
	for _, ev := range evs {
		if !strings.HasPrefix(ev.Type, "message.") {
			continue
		}
		serial, _ := ev.Data["msg_serial"].(uint64)
		m := e.state.Messages[serial]
		if m == nil || m.ContactEscalatedAt == 0 || seen[m.ContactEscalatedAt] {
			continue
		}
		id := m.ContactEscalatedAt
		seen[id] = true
		e.resolveContactIfClear(id, now)
	}
	for id, c := range e.state.Contacts {
		if c.MailboxFull && c.ResolvedAt.IsZero() {
			e.resolveContactIfClear(id, now)
		}
	}
}

func (e *Engine) resolveContactIfClear(id uint64, now time.Time) {
	c := e.state.Contacts[id]
	if c == nil || !c.ResolvedAt.IsZero() {
		return
	}
	if c.MailboxFull {
		if e.state.MailboxCapacity(c.Recipient).Depth >= e.state.Limits.MaxMailboxDepth {
			return
		}
	} else {
		for _, item := range e.state.Messages {
			if item.ContactEscalatedAt == id && item.State == core.MsgStatePending {
				return
			}
		}
	}
	op := &core.Op{Kind: core.OpContactResolved, ContactSerial: id}
	if err := e.state.Admit(op); err != nil {
		return
	}
	if _, err := e.applyAndLedger(op, now); err != nil {
		slog.Error("could not record resolved contact alert", "contact", id, "err", err)
	}
}

// contactPostedDecision is the only step that settles an outstanding contact.
// A relay queue or notification attempt does not, even when it returned OK.
func (e *Engine) contactPostedDecision(serial uint64, now time.Time) {
	if c := e.state.Contacts[serial]; c != nil && c.HostAgent != "" {
		return // This contact had no human delivery to confirm.
	}
	op := &core.Op{Kind: core.OpContactNotified, ContactSerial: serial}
	if err := e.state.Admit(op); err != nil {
		return
	}
	res, err := e.applyAndLedger(op, now)
	if err != nil {
		slog.Error("could not ledger a posted contact receipt", "contact", serial, "err", err)
		return
	}
	if res["deduplicated"] == true {
		return
	}
	c := e.state.Contacts[serial]
	e.notifyClaudeContactSenders(c, now)
}

func (e *Engine) contactPostingState(c *core.ContactEscalation) string {
	if !c.ResolvedAt.IsZero() {
		return "resolved"
	}
	if c.MailboxFull {
		return "routed_to_agents"
	}
	if c.HostAgent != "" {
		return "routed_to_host"
	}
	if !c.NotifiedAt.IsZero() {
		return "posted"
	}
	if e.contactAttempts[c.Serial].failure != "" {
		return "failed"
	}
	return "pending"
}

func (e *Engine) notifyClaudeContactSenders(c *core.ContactEscalation, now time.Time) {
	if c.BindingScoped {
		return // read_mail projects posting evidence for scoped contact receipts
	}
	l := e.state.Agents[c.Recipient]
	if l == nil || surfaceOf(l) != harnessenv.ClaudeDesktop || c.Reason != core.ContactClaudeUnavailable {
		return
	}
	for _, m := range e.state.Inbox(l.ID) {
		if m.ContactEscalatedAt == c.Serial &&
			e.notifyAppOpenSender(l, m, "delivery to the original app is unconfirmed", now) {
			e.wakeAppContactSender(m, now)
		}
	}
}

func (e *Engine) noteContactPosted(serial uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = e.query(ctx, func() core.Result {
		e.contactPostedDecision(serial, time.Now())
		return nil
	})
}

// hasWakeRoute asks for reachability without consuming a cooldown or queuing
// another command. A wakeFor miss may mean an in-flight/queued wake, not an
// unreachable recipient; only a missing route can justify escalation.
func (e *Engine) hasWakeRoute(l *core.Agent) bool {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	_, _, ok := e.wakeRoute(l)
	return ok
}

func (e *Engine) deferContactForLiveTurn(l *core.Agent) bool {
	return !e.hasWakeRoute(l) && e.contactLooksLive(l)
}

func (e *Engine) contactRouteMissingNow(l *core.Agent) bool {
	return !e.hasWakeRoute(l) && !e.socketMayHaveAppeared(l)
}

func (e *Engine) vouchedContactParent(l *core.Agent) *core.Agent {
	parent := e.state.OpenVouchedParent(l)
	// An independent binding can still recover its own socket or app route.
	if parent == nil || hostedHeadlessly(l) || threadIDOf(l) != "" ||
		e.socketOwnsDelivery(l) || !e.contactRouteMissingNow(l) {
		return nil
	}
	return parent
}

func (e *Engine) decorateVouchedContact(view map[string]any, l *core.Agent) bool {
	if parent := e.vouchedContactParent(l); parent != nil {
		view["status"] = l.Status
		view["wake"] = "hosted by " + parent.ID + ". Mail waits for the parent to resume it."
		view["host_agent"] = parent.ID
		return true
	}
	return false
}

// escalateContact runs only on the writer, after wake route classification.
// The system op contains a source serial, never a participant's text.
func (e *Engine) escalateContact(agent string) {
	l := e.state.Agents[agent]
	if hostedHeadlessly(l) {
		e.escalateHeadlessContact(l)
		return
	}
	if e.finishedExecQueueBinding(l) {
		e.mailFinishedExecBinding(l, time.Now())
		return
	}
	if l == nil || l.Retired() || agent == e.humanIdentityLocked() ||
		e.hasWakeRoute(l) || e.recentlyInTouch(l) || e.contactLooksLive(l) {
		return
	}
	if parent := e.vouchedContactParent(l); parent != nil {
		e.escalateHostedContact(l, parent, core.ContactVouchedParentHosted)
		return
	}
	if hasNoSessionOrHarness(l) || unboundGuestWithoutMailReads(l) {
		return
	}
	e.escalateUnreadContact(l)
}

func (e *Engine) escalateUnreadContact(l *core.Agent) {
	alert, closedClaude := e.closedClaudeBinding(l)
	if closedClaude && e.coveredByColdClaude(l.ID) {
		return
	}
	var episode uint64
	if closedClaude {
		episode = e.closedClaudeContactEpisode(l)
	}
	for _, m := range e.state.Inbox(l.ID) {
		if m.State != core.MsgStatePending || m.Consumed || m.ContactEscalatedAt != 0 || !m.ContactEligible() {
			continue
		}
		if closedClaude && e.offerClaudeRelay(l, m, alert.appSession) != nil {
			continue
		}
		e.recordContactEscalation(l, m, alert, closedClaude, episode)
		c := e.state.Contacts[m.ContactEscalatedAt]
		if closedClaude && c != nil && c.Reason == core.ContactClaudeUnavailable {
			episode = c.Serial
		}
	}
}

func (e *Engine) recordContactEscalation(
	l *core.Agent, m *core.Message, alert appBindingAlert, closedClaude bool, episode uint64,
) {
	op := &core.Op{Kind: core.OpContactEscalate, MsgSerial: m.Serial}
	if closedClaude {
		op.Kind, op.ContactReason, op.AgentID = core.OpContactDiagnosed, core.ContactClaudeUnavailable, l.ID
	}
	if episode != 0 {
		op.Kind, op.ContactSerial = core.OpContactJoin, episode
	}
	now := time.Now()
	e.markWakeStage(l.ID, "contact ledger append")
	res, err := e.recordBindingContact(l, op, now)
	if err != nil {
		slog.Error("could not record contact escalation", "agent", l.ID, "msg", m.Serial, "err", err)
		return
	}
	e.markWakeStage(l.ID, "contact ledger appended")
	if res["deduplicated"] == true {
		return
	}
	if rec := e.contactAttempts[m.ContactEscalatedAt]; rec.urgent != nil && highPriorityContact(m) {
		close(rec.urgent)
		rec.urgent = nil
		e.contactAttempts[m.ContactEscalatedAt] = rec
	}
	if !closedClaude {
		return
	}
	slog.Info("Claude Desktop wake unavailable; mail linked to a contact alert", "agent", l.ID,
		"app_session", alert.appSession, "cli_session", alert.thread, "sender", m.From,
		"msg", m.Serial, "contact", m.ContactEscalatedAt)
	if c := e.state.Contacts[m.ContactEscalatedAt]; c != nil && !c.NotifiedAt.IsZero() &&
		e.notifyAppOpenSender(l, m, "delivery to the original app is unconfirmed", now) {
		e.wakeAppContactSender(m, now)
	}
}

// An app reopening is still a route while it is pending. Only an observed
// failure/no mapping returns here; a deferred open never escalates by itself.
func (e *Engine) contactAfterAppFailure(agent string, created uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = e.query(ctx, func() core.Result {
		l := e.state.Agents[agent]
		if l != nil && l.CreatedSerial == created {
			e.escalateContact(agent)
			for _, m := range e.state.Inbox(agent) {
				if m.State == core.MsgStatePending && m.ContactEligible() {
					now := time.Now()
					if e.notifyAppOpenSender(l, m, "the app could not make this session reachable", now) {
						e.wakeAppContactSender(m, now)
					}
				}
			}
		}
		return nil
	})
}
