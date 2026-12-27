// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "time"

// FeatureSeatHold fences older readers before the first recorded opening or
// session-route closure and protects those facts after compaction.
const FeatureSeatHold = "seat-hold/v1"

// SeatHold describes a board transition. It does not attest to a person's
// identity or to exclusive possession of a credential.
type SeatHold struct {
	Method     string
	Serial     uint64
	Generation uint64
}

// NeedsSeatHoldFence predicts whether a prepared opening can record a new
// observation. A version marker must precede that record, but a credential
// retry must keep its existing no-write behavior. Only used before the fence
// exists. The actual observation is still recorded by the transition.
func (s *State) NeedsSeatHoldFence(op *Op, now time.Time) bool {
	if !op.RecordSeatHold {
		return false
	}
	switch op.Kind {
	case OpRegister:
		return s.registrationOpensSeat(op, now)
	case OpResume:
		agent := s.Agents[s.Nonces[op.Nonce]]
		return agent != nil && agent.Status != StatusClosed && op.ResumeID != "" && s.resumeRetryReceipt(agent, op) == nil
	case OpRotateAgentCredentials:
		agent := s.AgentByToken(op.Token)
		return agent != nil && !rotationAlreadyCommitted(agent, op)
	case OpRespond:
		return s.approvalOpensSeat(op)
	default:
		return true
	}
}

func (s *State) approvalOpensSeat(op *Op) bool {
	msg := s.Messages[op.MsgSerial]
	actor := s.AgentByToken(op.Token)
	return msg != nil && actor != nil && msg.To == actor.ID &&
		(!msg.Terminal() || msg.State == MsgStateQueued) && op.PriorAdoptionSerial == 0
}

func (s *State) registrationOpensSeat(op *Op, now time.Time) bool {
	id, known := s.Nonces[op.Nonce]
	if !known || op.Nonce == "" {
		return true
	}
	agent := s.Agents[id]
	if liveRegisterRetry(agent, now, op.registerTTL(s)) {
		_, changed, _ := agent.resumeWork(op)
		return changed && op.V7Semantics || !changed && op.ReattachParentCreated != 0
	}
	return agent != nil && agent.Name == op.Name
}

func (s *State) recordSeatHold(op *Op, agent *Agent, method string) {
	if !op.RecordSeatHold {
		// Old operations supply no evidence. This also handles a tail written
		// by a pre-feature writer after an earlier observed opening.
		agent.SeatHold = nil
		return
	}
	generation := uint64(1)
	if agent.SeatHold != nil {
		generation = agent.SeatHold.Generation + 1
	}
	agent.SeatHold = &SeatHold{Method: method, Serial: s.Serial + 1, Generation: generation}
}

// SeatStatus projects only the facts an ordinary board member may read.
func (a *Agent) SeatStatus() Result {
	hold := SeatHold{Method: "unknown"}
	if a.SeatHold != nil {
		hold = *a.SeatHold
	}
	return Result{
		"agent_id": a.ID, "created_serial": a.CreatedSerial,
		"last_opened_by": hold.Method, "last_opened_serial": hold.Serial, "generation": hold.Generation,
		"session_route": a.seatSessionRoute(),
	}
}

func (a *Agent) seatSessionRoute() string {
	if a.reattachRequiresNonce() || a.Status == StatusClosed || a.Status == StatusArchived {
		return "closed"
	}
	if a.SessionID != "" || len(a.SessionAliases) > 0 {
		// Report the core route conservatively. Actual registration still
		// checks host, other holders and the engine's recovery admission.
		return "open"
	}
	return "unknown"
}

func (a *Agent) reattachRequiresNonce() bool {
	return a.Nonce != "" && !a.NonceMinted
}

func (s *State) admitSeatRouteClosure(op *Op) error {
	if op.Kind == OpUpdate && op.CloseSessionRoute {
		if agent := s.AgentByToken(op.Token); agent != nil && agent.Nonce == "" {
			return errf("E_NO_RECOVERY_NONCE",
				"ask a coordinator or the operator for recovery; "+
					"this seat needs a saved nonce before closing its session route",
				"this seat has no recovery nonce")
		}
	}
	return nil
}

// HasSeatHoldData lets a snapshot declare which readers must preserve its
// observed openings. A ledgered closure is fenced even if every seat is purged.
func (s *State) HasSeatHoldData() bool {
	for _, agent := range s.Agents {
		if agent != nil && agent.SeatHold != nil {
			return true
		}
	}
	return false
}
