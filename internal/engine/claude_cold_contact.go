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
)

type claudeColdCandidate struct {
	core.ClaudeColdSeat
	checkedAt time.Time
	live      bool
}

func (e *Engine) claudeColdWorkSeat(a *core.Agent, now time.Time) (core.ClaudeColdSeat, bool) {
	if a == nil || a.Retired() || surfaceOf(a) != harnessenv.ClaudeDesktop || !e.ownsHost(a) {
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
	if !ok {
		return claudeColdCandidate{}, false
	}
	if a.PID > 0 && e.prober.Alive(a.PID) && (a.ProcStart == 0 || e.sameProcess(a)) {
		return claudeColdCandidate{}, false
	}
	if _, ok := peerSessionIn(e.peerSnapshot(), sessionsOf(a)); ok {
		return claudeColdCandidate{}, false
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
	if e.claudeColdBoot.IsZero() || e.claudeColdScanning {
		return
	}
	candidates := e.claudeColdCandidates(time.Now())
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
	var seats []core.ClaudeColdSeat
	for _, c := range observed {
		if seat, ok := e.confirmColdClaudeSeat(c, now); ok {
			seats = append(seats, seat)
		}
	}
	op := &core.Op{Kind: core.OpClaudeColdObserved, ColdClaudeSince: since.UTC(), ColdClaudeSeats: seats}
	var res core.Result
	err := e.state.Admit(op)
	if err == nil {
		res, err = e.applyAndLedger(op, now)
	}
	if err != nil {
		slog.Error("could not record the cold Claude Desktop seats", "err", err)
		return
	}
	if res["changed"] == true {
		slog.Info("Claude Desktop cold contact updated", "seats", len(seats), "observed_at", now)
	}
	e.postColdClaudeContact(false)
}

func (e *Engine) confirmColdClaudeSeat(c claudeColdCandidate, now time.Time) (core.ClaudeColdSeat, bool) {
	a := e.state.Agents[c.Agent]
	current, ok := e.claudeColdCandidate(a, now)
	if c.live || !ok || current.CreatedSerial != c.CreatedSerial || current.Session != c.Session {
		return core.ClaudeColdSeat{}, false
	}
	if seen, _ := e.seenEvidence(a, false); seen.After(c.checkedAt) {
		return core.ClaudeColdSeat{}, false
	}
	if c.AppSession != "" {
		return c.ClaudeColdSeat, true
	}
	// Missing app records are not evidence that a known outage ended.
	if prior := e.state.ColdClaudeContact; prior != nil {
		for _, seat := range prior.Seats {
			if seat.Agent == c.Agent && seat.CreatedSerial == c.CreatedSerial && seat.Session == c.Session {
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
	OpenURL string `json:"open_url"`
}

func (e *Engine) claudeColdView(c *core.ClaudeColdContact, now time.Time) claudeColdView {
	v := claudeColdView{Serial: c.Serial, Since: c.Since}
	for _, seat := range c.Seats {
		if current, ok := e.claudeColdWorkSeat(e.state.Agents[seat.Agent], now); ok &&
			seat.CreatedSerial == current.CreatedSerial && seat.Session == current.Session {
			argv := harnessenv.ClaudeOpenArgv(seat.AppSession)
			if len(argv) == 2 {
				v.Seats = append(v.Seats, claudeColdRow{Agent: seat.Agent, Name: e.agentName(seat.Agent), OpenURL: argv[1]})
			}
		}
	}
	return v
}

func (e *Engine) postColdClaudeContact(remind bool) {
	c := e.state.ColdClaudeContact
	if c == nil || c.Notices >= 2 || (c.Notices != 0 && !remind) {
		return
	}
	available, _ := e.localHumanNotifier()
	if e.HumanRelays() == 0 && !available() {
		return
	}
	now := time.Now().UTC()
	v := e.claudeColdView(c, now)
	if len(v.Seats) == 0 {
		return
	}
	res, err := e.saveColdClaudeNotice(v, c.Notices != 0, now)
	if err != nil {
		slog.Warn("could not save grouped Claude Desktop contact", "err", err)
		return
	}
	e.deliverHuman(res, false)
}

func (e *Engine) saveColdClaudeNotice(v claudeColdView, reminder bool, now time.Time) (core.Result, error) {
	human := e.humanIdentityLocked()
	if human == "" {
		id, _, err := e.humanAgentLocked(now)
		if err != nil {
			return nil, err
		}
		human = id
	}
	reporter := e.state.Agents[e.dibsRowLocked()]
	if reporter == nil || reporter.Token == "" || reporter.Status != core.StatusActive {
		res, err := e.exec(dibsRegistration(), now)
		_, token, err := dibsRegistrationResult(res, err)
		if err != nil {
			return nil, err
		}
		reporter = e.state.AgentByToken(token)
	}
	var body strings.Builder
	if reminder {
		body.WriteString("Still awaiting contact. ")
	}
	fmt.Fprintf(&body, "%d Claude Desktop seats cold since %s. Open the affected sessions from the Dibs board.",
		len(v.Seats), v.Since.Format(time.RFC3339))
	for _, seat := range v.Seats {
		fmt.Fprintf(&body, "\n%s: %s", seat.Name, seat.OpenURL)
	}
	op := &core.Op{
		Kind: core.OpClaudeColdNotified, MsgSerial: v.Serial, AgentID: reporter.ID, Token: reporter.Token,
		To: human, MsgType: core.MsgNotify, Body: body.String(),
		MailboxCapacity: true, MailboxUnreadOnly: true,
	}
	if err := e.state.Admit(op); err != nil {
		return nil, err
	}
	return e.applyAndLedger(op, now)
}

func (e *Engine) coveredByColdClaude(agent string) bool {
	c := e.state.ColdClaudeContact
	if c == nil {
		return false
	}
	a := e.state.Agents[agent]
	return a != nil && slices.ContainsFunc(c.Seats, func(seat core.ClaudeColdSeat) bool {
		return seat.Agent == agent && seat.CreatedSerial == a.CreatedSerial && seat.Session == threadIDOf(a)
	})
}
