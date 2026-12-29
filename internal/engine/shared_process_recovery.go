// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

type recoveryOpening struct {
	serial uint64
	at     time.Time
}

// Only the running writer observes this window. Replayed contact and peer
// activity cannot make any part of the interval count after a restart.
type recoveryObservation struct {
	started       time.Time
	serial        uint64
	openings      map[string]recoveryOpening
	contacts      map[string]contactEvidence
	subscriptions map[subscriptionSeat]int
}

func (o *recoveryObservation) noteOpenings(st *core.State, op *core.Op, events []core.Event) {
	if !op.RecordSeatHold {
		return
	}
	for _, event := range events {
		row := st.Agents[event.Agent]
		if row == nil || row.SeatHold == nil || row.SeatHold.Serial != event.Serial {
			continue
		}
		if o.openings == nil {
			o.openings = make(map[string]recoveryOpening)
		}
		o.openings[row.ID] = recoveryOpening{serial: event.Serial, at: event.TS}
	}
}

func (o *recoveryObservation) noteContact(row *core.Agent, now time.Time) {
	if o.contacts == nil {
		o.contacts = make(map[string]contactEvidence)
	}
	o.contacts[row.ID] = contactEvidence{created: row.CreatedSerial, at: now}
}

func (o *recoveryObservation) prune(st *core.State) {
	for id, opening := range o.openings {
		if row := st.Agents[id]; row == nil || row.SeatHold == nil || row.SeatHold.Serial != opening.serial {
			delete(o.openings, id)
		}
	}
	for id, contact := range o.contacts {
		if row := st.Agents[id]; row == nil || row.CreatedSerial != contact.created {
			delete(o.contacts, id)
		}
	}
}

func (o *recoveryObservation) window(
	a, b *core.Agent, now time.Time, ttl time.Duration,
) (*core.SharedRecoveryWindow, error) {
	if o.subscriptions[subscriptionSeat{id: a.ID, created: a.CreatedSerial}] > 0 {
		return nil, &core.Error{
			Code: "E_AGENT_LIVE", Msg: "the source still holds an authenticated inbox subscription",
			Hint: "close the source's inbox subscriptions, then allow a full idle window before " +
				"previewing merge_agents(dry_run:true)",
		}
	}
	since := o.started
	if since.IsZero() {
		return nil, mergeProcessRefusal(a.ID, "wait for a running daemon to observe a full idle window")
	}
	if serial := b.SeatHold.Serial; serial > o.serial {
		opening := o.openings[b.ID]
		if opening.serial != serial || opening.at.IsZero() {
			return nil, mergeProcessRefusal(a.ID,
				"restart the daemon to begin a complete observation window for this survivor")
		}
		if opening.at.After(since) {
			since = opening.at
		}
	}
	if c := o.contacts[a.ID]; c.created == a.CreatedSerial && c.at.After(since) {
		since = c.at
	}
	if remaining := ttl - now.Sub(since); remaining > 0 {
		remaining = (remaining + time.Second - 1).Truncate(time.Second)
		return nil, &core.Error{
			Code: "E_AGENT_LIVE",
			Msg:  "replacement recovery has not observed a full idle window without source credential contact",
			Hint: fmt.Sprintf(
				"%s remaining without source credential contact. Keep this daemon running, then preview "+
					"merge_agents(dry_run:true) again", remaining),
		}
	}
	return &core.SharedRecoveryWindow{
		SourceOpened: a.SeatHold.Serial, SurvivorOpened: b.SeatHold.Serial, Since: since, ObservedAt: now,
	}, nil
}

func (e *Engine) sharedRecoveryDecision(
	r *core.RecoveryRequest, lead *core.Agent, now time.Time,
) (*core.MergeActor, *core.SharedRecoveryWindow, error) {
	if lead == nil || lead.Gone() || !lead.IsCoordinator() {
		return nil, nil, core.ErrNotCoordinator
	}
	a, b := e.state.Agents[r.From], e.state.Agents[r.Into]
	if !recoveryIncarnations(r, a, b, lead) {
		return nil, nil, recoveryStale()
	}
	// Keep the active-source refusal for pairs that cannot use the exception.
	// Only an eligible pair reaches the additional consent checks.
	evidence := e.sharedRecoveryProcess(a, b)
	if err := e.state.SharedProcessRecoveryEligibility(a.ID, b.ID, evidence); err != nil {
		return nil, nil, err
	}
	if lead.ID == a.ID || lead.SameHands(a) {
		return nil, nil, recoveryWrongHand()
	}
	if err := e.recoveryCustody(a, b, lead); err != nil {
		return nil, nil, err
	}
	window, err := e.recoveryClock.window(a, b, now, e.state.Limits.IdleTTL)
	if err != nil {
		return nil, nil, err
	}
	return &core.MergeActor{
		ID: lead.ID, Created: lead.CreatedSerial, Authority: "coordinator", Evidence: evidence,
	}, window, nil
}

// Only a kernel observation on this host can verify a shared live process.
func (e *Engine) sharedRecoveryProcess(a, b *core.Agent) core.MergeEvidence {
	evidence := core.MergeEvidence{Source: a.ID, Created: a.CreatedSerial, PID: a.PID, ProcStart: a.ProcStart}
	if a.Agent != nil && b.Agent != nil && a.Agent.HostID != "" && a.Agent.HostID == b.Agent.HostID &&
		e.ownsHost(a) && a.PID > 1 && a.PID == b.PID && a.ProcStart > 0 && a.ProcStart == b.ProcStart &&
		e.sameProcess(a) {
		evidence.Host = a.Agent.HostID
		evidence.Known, evidence.Live = e.mergePIDObservation(a.PID)
	}
	return evidence
}
