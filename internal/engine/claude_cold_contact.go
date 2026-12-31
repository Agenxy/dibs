// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/humanask"
)

type claudeColdCandidate struct {
	core.ClaudeColdSeat
	checkedAt time.Time
	live      bool
}

func (e *Engine) claudeColdWorkSeat(a *core.Agent, now time.Time) (core.ClaudeColdSeat, bool) {
	if a == nil || a.Retired() || surfaceOf(a) != harnessenv.ClaudeDesktop {
		return core.ClaudeColdSeat{}, false
	}
	thread := threadIDOf(a)
	if thread == "" || a.GuessedSession(thread) || !a.SessionIsCurrent(thread) {
		return core.ClaudeColdSeat{}, false
	}
	seat := core.ClaudeColdSeat{Agent: a.ID, CreatedSerial: a.CreatedSerial, Session: thread}
	if len(e.obligationsOf(a.ID, now)) != 0 {
		return seat, true
	}
	for _, m := range e.state.Inbox(a.ID) {
		if m.UnconsumedEnvelope() {
			return seat, true
		}
	}
	return core.ClaudeColdSeat{}, false
}

func (e *Engine) claudeColdCandidate(a *core.Agent, now time.Time) (claudeColdCandidate, bool) {
	seat, ok := e.claudeColdWorkSeat(a, now)
	if !ok || !e.ownsHost(a) {
		return claudeColdCandidate{}, false
	}
	if a.PID > 0 && e.prober.Alive(a.PID) && (a.ProcStart == 0 || e.sameProcess(a)) {
		return claudeColdCandidate{}, false
	}
	if _, ok := peerSessionIn(e.peerSnapshot(), sessionsOf(a)); ok {
		return claudeColdCandidate{}, false
	}
	if contact, ok := e.closedClaudeBinding(a); ok {
		seat.AppSession = contact.appSession
	}
	return claudeColdCandidate{ClaudeColdSeat: seat, checkedAt: now}, true
}

// The writer captures seat identities and work. Only this host's filesystem
// and process observations run in the scan, with no launching or socket write.
func (e *Engine) claudeColdCandidates(now time.Time) []claudeColdCandidate {
	var candidates []claudeColdCandidate
	for _, id := range sortedAgentIDs(e.state) {
		if candidate, ok := e.claudeColdCandidate(e.state.Agents[id], now); ok {
			candidates = append(candidates, candidate)
		}
	}
	return candidates
}

func observeColdClaude(candidates []claudeColdCandidate) []claudeColdCandidate {
	for i := range candidates {
		c := &candidates[i]
		app, current := harnessenv.ClaudeAppSessionNow("", c.Session)
		if sidecar := harnessenv.ClaudeHostSession(c.Session); sidecar != "" && sidecar != app {
			app, current = sidecar, ""
		}
		if app == "" {
			app = c.AppSession
		}
		c.live = app != "" && harnessenv.ClaudeDesktopProcessPresent(app, c.Session, current)
		if harnessenv.IsClaudeAppSession(app) {
			c.AppSession = app
		}
	}
	return candidates
}

func (e *Engine) bootClaudeColdContact(now time.Time) {
	clock, ok := e.prober.(interface{ BootTime() time.Time })
	if !ok {
		return
	}
	e.claudeColdBoot = clock.BootTime().UTC()
	if !e.claudeColdBoot.IsZero() {
		since := e.claudeColdBoot
		candidates := e.claudeColdCandidates(now)
		for _, c := range candidates {
			start := e.state.Agents[c.Agent].ProcStart
			if start == 0 || start >= since.UnixMilli() {
				since = now
				break
			}
		}
		e.applyColdClaude(observeColdClaude(candidates), since)
	}
}

func (e *Engine) scanColdClaude() {
	hasObservations := !e.claudeColdBoot.IsZero() || len(e.claudeHostEvidence) != 0 || e.state.ColdClaudeContact != nil
	if e.claudeColdScanning || !hasObservations {
		return
	}
	var candidates []claudeColdCandidate
	if !e.claudeColdBoot.IsZero() {
		candidates = e.claudeColdCandidates(time.Now())
	}
	e.claudeColdScanning = true
	finish := e.startWakeWorker("", "claude-cold-contact")
	go func() {
		defer finish()
		e.primePeerSessions()
		cold := observeColdClaude(candidates)
		_, _ = e.query(e.deliveryContext(), func() core.Result {
			e.claudeColdScanning = false
			e.applyColdClaude(cold, time.Now())
			return nil
		})
	}()
}

func (e *Engine) applyColdClaude(observed []claudeColdCandidate, since time.Time) {
	now := time.Now().UTC()
	seats := e.observedColdClaudeRoster(observed, now)
	if !e.recordColdClaudeRoster(seats, since, now) {
		return
	}
	for _, seat := range seats {
		l := e.state.Agents[seat.Agent]
		if alert, ok := e.closedClaudeDelivery(l); ok {
			e.relayPendingClaudeAsks(l, alert.appSession)
		}
	}
	e.postColdClaudeContact()
}

func (e *Engine) observedColdClaudeRoster(observed []claudeColdCandidate, now time.Time) []core.ClaudeColdSeat {
	byAgent := make(map[string]core.ClaudeColdSeat)
	if group := e.state.ColdClaudeContact; group != nil {
		for _, seat := range group.Seats {
			// Disappearance of work or an unavailable probe says nothing
			// about the session's reachability.
			if a := e.state.Agents[seat.Agent]; e.coldClaudeSeatCurrent(a, seat) && !e.coldClaudeReached(a) {
				byAgent[a.ID] = seat
			}
		}
	}
	for _, c := range observed {
		if c.live {
			if seat, ok := byAgent[c.Agent]; ok && seat == c.ClaudeColdSeat {
				delete(byAgent, c.Agent)
			}
			continue
		}
		if seat, ok := e.confirmColdClaudeSeat(c, now); ok {
			byAgent[seat.Agent] = seat
		}
	}
	for _, seat := range e.joinedColdClaudeSeats(now) {
		byAgent[seat.Agent] = seat
	}
	seats := make([]core.ClaudeColdSeat, 0, len(byAgent))
	for _, seat := range byAgent {
		seats = append(seats, seat)
	}
	return seats
}

func (e *Engine) recordColdClaudeRoster(seats []core.ClaudeColdSeat, since, now time.Time) bool {
	slices.SortFunc(seats, func(a, b core.ClaudeColdSeat) int { return strings.Compare(a.Agent, b.Agent) })
	var prior []core.ClaudeColdSeat
	if c := e.state.ColdClaudeContact; c != nil {
		prior = c.Seats
	}
	if slices.Equal(prior, seats) {
		return true
	}
	op := &core.Op{
		Kind: core.OpClaudeColdObserved, ColdClaudeSince: since.UTC(), ColdClaudeSeats: seats, ContactOnce: true,
	}
	var res core.Result
	err := e.state.Admit(op)
	if err == nil {
		res, err = e.applyAndLedger(op, now)
	}
	if err != nil {
		slog.Error("could not record the cold Claude Desktop seats", "err", err)
		return false
	}
	if res["changed"] == true {
		slog.Info("Claude Desktop cold contact updated", "seats", len(seats), "observed_at", now)
	}
	return true
}

func (e *Engine) coldClaudeSeatCurrent(a *core.Agent, seat core.ClaudeColdSeat) bool {
	return !a.Retired() && a.CreatedSerial == seat.CreatedSerial && surfaceOf(a) == harnessenv.ClaudeDesktop &&
		threadIDOf(a) == seat.Session && a.SessionIsCurrent(seat.Session) &&
		(e.ownsHost(a) && seat.HostID == "" || seat.HostID != "" && e.remoteHostOf(a) == seat.HostID)
}

func (e *Engine) coldClaudeReached(a *core.Agent) bool {
	if e.ownsHost(a) {
		if a.PID > 1 && e.sameProcess(a) {
			return true
		}
		_, ok := peerSessionIn(e.peerSnapshot(), sessionsOf(a))
		return ok
	}
	obs, known := e.joinedClaudeEvidence(a)
	return known && obs.Process.PID > 1
}

// A successful call or harness observation ends the current recorded outage
// even if its mail has already been read or withdrawn.
func (e *Engine) closeColdClaudeSeat(a *core.Agent, now time.Time) {
	group := e.state.ColdClaudeContact
	if seat, ok := group.Seat(a, threadIDOf(a)); ok {
		seats := slices.DeleteFunc(slices.Clone(group.Seats), func(other core.ClaudeColdSeat) bool {
			return other == seat || !e.coldClaudeSeatCurrent(e.state.Agents[other.Agent], other)
		})
		e.recordColdClaudeRoster(seats, group.Since, now)
	}
}

func (e *Engine) joinedColdClaudeSeats(now time.Time) []core.ClaudeColdSeat {
	var seats []core.ClaudeColdSeat
	for _, a := range e.state.Agents {
		if !e.joinedClaudeCandidate(a) {
			continue
		}
		seat, work := e.claudeColdWorkSeat(a, now)
		if !work {
			continue
		}
		obs, known := e.joinedClaudeEvidence(a)
		if known && obs.Cold && !e.lastEvidenceOf(a).After(obs.started) &&
			!e.hasWakeRoute(a) && !e.socketOwnsDelivery(a) {
			seat.AppSession, seat.HostID = obs.App, obs.principal.HostID
			seats = append(seats, seat)
		}
	}
	return seats
}

func (e *Engine) confirmColdClaudeSeat(c claudeColdCandidate, now time.Time) (core.ClaudeColdSeat, bool) {
	a := e.state.Agents[c.Agent]
	current, ok := e.claudeColdCandidate(a, now)
	if c.live || !ok || current.CreatedSerial != c.CreatedSerial || current.Session != c.Session {
		return core.ClaudeColdSeat{}, false
	}
	if seen, _ := e.evidenceWithSource(a, false); seen.After(c.checkedAt) {
		return core.ClaudeColdSeat{}, false
	}
	if c.AppSession != "" {
		return c.ClaudeColdSeat, true
	}
	// Missing app records are not evidence that a known outage ended.
	if prior := e.state.ColdClaudeContact; prior != nil {
		for _, seat := range prior.Seats {
			if seat.Agent == c.Agent && seat.HostID == "" &&
				seat.CreatedSerial == c.CreatedSerial && seat.Session == c.Session {
				return seat, true
			}
		}
	}
	return core.ClaudeColdSeat{}, false
}

type claudeColdView struct {
	Serial uint64          `json:"serial"`
	Since  time.Time       `json:"since"`
	Seats  []claudeColdRow `json:"seats"`
}

type claudeColdRow struct {
	Agent   string `json:"agent"`
	Name    string `json:"name"`
	Host    string `json:"host,omitempty"`
	OpenURL string `json:"open_url"`
}

func (e *Engine) claudeColdView(c *core.ClaudeColdContact, now time.Time) claudeColdView {
	v := claudeColdView{Serial: c.Serial, Since: c.Since}
	for _, seat := range c.Seats {
		if current, ok := e.claudeColdWorkSeat(e.state.Agents[seat.Agent], now); ok &&
			seat.CreatedSerial == current.CreatedSerial && seat.Session == current.Session &&
			(seat.HostID == "" || e.state.Agents[seat.Agent].Agent.HostID == seat.HostID) &&
			e.coldClaudeAppCurrent(e.state.Agents[seat.Agent], seat.AppSession) {
			argv := harnessenv.ClaudeOpenArgv(seat.AppSession)
			if len(argv) == 2 {
				row := claudeColdRow{Agent: seat.Agent, Name: e.agentName(seat.Agent), OpenURL: argv[1]}
				if a := e.state.Agents[seat.Agent]; e.remoteHostOf(a) != "" {
					row.Host = e.contactHost(a)
				}
				v.Seats = append(v.Seats, row)
			}
		}
	}
	return v
}

func (e *Engine) postColdClaudeContact() {
	c := e.state.ColdClaudeContact
	if c == nil || c.Offered() {
		return
	}
	e.offerColdClaudeNotice(c, 0, nil)
}

func (e *Engine) postColdClaudeAsk(agent string, m *core.Message, projects []string) {
	c := e.state.ColdClaudeContact
	if c.Offered() || !e.coveredByColdClaude(agent) || m.Serial <= max(c.Serial, c.LastAskSerial) ||
		m.State != core.MsgStatePending || m.Consumed || !m.ContactEligible() ||
		(m.Type != core.MsgQuestion && m.Type != core.MsgRequest) {
		return
	}
	e.offerColdClaudeNotice(c, m.Serial, projects)
}

func (e *Engine) offerColdClaudeNotice(c *core.ClaudeColdContact, msg uint64, projects []string) {
	available, ask := e.localHumanNotifier()
	local := available()
	if !local && e.HumanRelays() == 0 {
		return
	}
	now := time.Now().UTC()
	v := e.claudeColdView(c, now)
	v.Seats = slices.DeleteFunc(v.Seats, func(row claudeColdRow) bool {
		target := e.state.Agents[row.Agent]
		return e.activeClaudeRelay(target) != nil || e.waitingForJoinedClaudeRelay(target)
	})
	if len(v.Seats) == 0 {
		return
	}
	op := &core.Op{Kind: core.OpClaudeColdNotified, ContactSerial: c.Serial, MsgSerial: msg, ContactOnce: true}
	if err := e.state.Admit(op); err != nil {
		slog.Warn("could not admit grouped Claude Desktop contact", "err", err)
		return
	}
	res, err := e.applyAndLedger(op, now)
	if err != nil {
		slog.Warn("could not save grouped Claude Desktop contact", "err", err)
		return
	}
	serial, ok := res["notice_serial"].(uint64)
	if !ok {
		return
	}
	body := v.noticeBody(projects, e.state.Limits.MaxBodyBytes)
	n := HumanNotice{
		Serial: serial, Node: e.state.NodeID, Type: core.MsgNotify, Priority: "high",
		From: "dibs", FromName: "Dibs", Body: body,
	}
	if e.enqueueHumanNotice(n) == 0 && local {
		e.humanDelivery.mu.Lock()
		profile := e.humanDelivery.nativeProfile
		e.humanDelivery.mu.Unlock()
		go func() {
			_, err := ask(humanask.Message{
				Serial: n.Serial, Node: n.Node, Type: n.Type, Priority: n.Priority,
				From: n.From, FromName: n.FromName, Body: n.Body, NotificationProfile: profile,
			})
			if err != nil {
				slog.Warn("could not post grouped Claude Desktop contact", "contact", v.Serial, "err", err)
			}
		}()
	}
}

func (v claudeColdView) noticeBody(projects []string, limit int) string {
	var body strings.Builder
	fmt.Fprintf(&body, "%d Claude Desktop seats cold since %s. Open the affected sessions from the Dibs board.",
		len(v.Seats), v.Since.Format(time.RFC3339))
	for _, project := range projects {
		line := fmt.Sprintf("\nNo reachable seat in %q.", project)
		if body.Len()+len(line) > limit {
			break
		}
		body.WriteString(line)
	}
	for _, seat := range v.Seats {
		line := fmt.Sprintf("\n%s: %s", seat.Name, seat.OpenURL)
		if seat.Host != "" {
			line = fmt.Sprintf("\n%s on %s: %s", seat.Name, seat.Host, seat.OpenURL)
		}
		if body.Len()+len(line) > limit {
			break
		}
		body.WriteString(line)
	}
	return body.String()
}

func (e *Engine) coveredByColdClaude(agent string) bool {
	a := e.state.Agents[agent]
	if a == nil {
		return false
	}
	seat, ok := e.state.ColdClaudeContact.Seat(a, threadIDOf(a))
	return ok && e.coldClaudeAppCurrent(a, seat.AppSession)
}

func (e *Engine) coldClaudeAppCurrent(a *core.Agent, app string) bool {
	if e.ownsHost(a) {
		return true
	}
	obs, ok := e.joinedClaudeEvidence(a)
	return ok && obs.Cold && obs.App == app && !e.lastEvidenceOf(a).After(obs.started)
}
