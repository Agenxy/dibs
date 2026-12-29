// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"strings"
	"time"
)

// FeatureSharedProcessRecovery covers the coordinator-only consent fence.
const FeatureSharedProcessRecovery = "shared-process-recovery/v1"

const activeRecoveryHint = "sign off the source, or ask an independent coordinator to preview " +
	"merge_agents(dry_run:true) for a replacement in the same process"

// SharedRecoveryWindow records the writer's continuous observation for
// approval. Replay uses the recorded effect and never rechecks this clock.
type SharedRecoveryWindow struct {
	SourceOpened   uint64    `json:"source_opened_serial"`
	SurvivorOpened uint64    `json:"survivor_opened_serial"`
	Since          time.Time `json:"since"`
	ObservedAt     time.Time `json:"observed_at"`
}

// UsesSharedRecoveryFence reports whether the request carries the shared-process fence format.
func (r *RecoveryRequest) UsesSharedRecoveryFence() bool {
	return r != nil && strings.HasPrefix(r.Fence, sharedRecoveryFencePrefix)
}

// SharedRecoveryFence binds a proposed shared-process recovery to the current board.
func (s *State) SharedRecoveryFence(r *RecoveryRequest, proposer string) string {
	proposal := *r
	proposal.Fence = sharedRecoveryFencePrefix
	return s.CurrentRecoveryFence(&proposal, proposer, 0)
}

// HasSharedRecoveryData is a boot and snapshot census.
func (s *State) HasSharedRecoveryData() bool {
	for _, msg := range s.Messages {
		if msg != nil && msg.Recovery.UsesSharedRecoveryFence() {
			return true
		}
	}
	return false
}

// SharedProcessRecoveryEligibility is used for preview and on writer admission.
// Only this recovery mode can pass structural merge checks with an active source.
func (s *State) SharedProcessRecoveryEligibility(from, into string, evidence MergeEvidence) error {
	if err := s.mergeSafety(from, into, true); err != nil {
		return err
	}
	if err := s.sharedRecoverySourceSafety(from, into, evidence); err != nil {
		return err
	}
	a, b := s.Agents[from], s.Agents[into]
	if a.SeatHold == nil || b.SeatHold == nil || a.SeatHold.Serial == 0 || a.SeatHold.Serial >= b.SeatHold.Serial {
		return errf("E_AGENT_LIVE",
			"use seat_status to check the opening order. Recover with the source credential or "+
				"ask for a reviewed merge after sign-off",
			"the board has no proof the survivor opened after the source's last opening")
	}
	if !evidence.Known || !evidence.Live || evidence.Source != from || evidence.Created != a.CreatedSerial ||
		!evidence.matchesProcess(a) || !evidence.matchesProcess(b) {
		return errf("E_AGENT_LIVE", "recover with the source credential or ask for a reviewed merge after source sign-off",
			"the source and survivor could not be verified in the same live local process")
	}
	if err := s.recoveryHistoryCapacity(a, b); err != nil {
		return err
	}
	return s.recoveryAddressCapacity(a, into)
}

func (s *State) sharedRecoverySourceSafety(from, into string, evidence MergeEvidence) error {
	a, b := s.Agents[from], s.Agents[into]
	hostA, hostB := agentHostID(a), agentHostID(b)
	if a.Status != StatusActive || b.Status != StatusActive ||
		!sameRecoveryIdentity(a, b, hostA, hostB) || (a.Role != "" && a.Role != RoleMember) ||
		len(a.Permissions) != 0 {
		return errf("E_AGENT_LIVE", activeRecoveryHint,
			"replacement recovery requires two active persistent seats on the same known host and harness, "+
				"with an unprivileged source")
	}
	if a.Parent != "" || b.Parent != "" || s.hasSharedProcessChild(from, into, evidence) {
		return errf("E_AGENT_LIVE",
			"recover the source with its own credential to preserve declared parent and child mailboxes",
			"the source or survivor has a declared parent or child relationship")
	}
	if len(a.Slots) != 0 {
		return errf("E_AGENT_LIVE", "close the source's open declarations before previewing replacement recovery",
			"the source has open declarations")
	}
	for _, claim := range s.Claims {
		if claim.Agent == from {
			return errf("E_AGENT_LIVE", "release the source's claims before previewing replacement recovery",
				"the source has open claims")
		}
	}
	return nil
}

func (s *State) hasSharedProcessChild(from, into string, evidence MergeEvidence) bool {
	if !evidence.Known || !evidence.Live {
		return false
	}
	for _, row := range s.Agents {
		if !row.Gone() && (row.Parent == from || row.Parent == into) && evidence.matchesProcess(row) {
			return true
		}
	}
	return false
}

func (s *State) admitSharedProcessRecovery(op *Op) error {
	if op.Kind != OpRespond || op.Disposition != "approve" || op.RecoveryActor == nil {
		// Initial admission precedes the writer's authenticated decision.
		return nil
	}
	m := s.Messages[op.MsgSerial]
	if m == nil || m.Terminal() || !m.Recovery.UsesSharedRecoveryFence() {
		return nil
	}
	r, decision, window := m.Recovery, op.RecoveryActor, op.SharedRecoveryWindow
	lead, a, b := s.Agents[m.From], s.Agents[r.From], s.AgentByToken(op.Token)
	if !sharedRecoveryParticipantsMatch(m, lead, a, b) || !sharedRecoveryCoordinatorMatches(r, lead, a, b, decision) {
		return errf("E_NOT_PERMITTED", activeRecoveryHint,
			"replacement recovery requires independent coordinator and survivor consent")
	}
	if err := s.SharedProcessRecoveryEligibility(r.From, r.Into, decision.Evidence); err != nil {
		return err
	}
	if window == nil || window.SourceOpened != a.SeatHold.Serial || window.SurvivorOpened != b.SeatHold.Serial ||
		window.Since.IsZero() || window.ObservedAt.Sub(window.Since) < s.Limits.IdleTTL {
		return errf("E_AGENT_LIVE", "preview again after a full observed idle window with no source credential contact",
			"replacement recovery lacks the complete observation window")
	}
	return nil
}

func sharedRecoveryParticipantsMatch(m *Message, lead, a, b *Agent) bool {
	r := m.Recovery
	return lead != nil && a != nil && b != nil && !lead.Gone() && lead.IsCoordinator() && m.To == r.Into &&
		b.ID == r.Into && b.CreatedSerial == r.SurvivorCreated && a.CreatedSerial == r.SourceCreated
}

func sharedRecoveryCoordinatorMatches(r *RecoveryRequest, lead, a, b *Agent, decision *MergeActor) bool {
	return lead.ID != a.ID && !lead.SameHands(a) && lead.OtherHands(b) && lead.CreatedSerial == r.CoordinatorCreated &&
		decision.Authority == "coordinator" && decision.ID == lead.ID && decision.Created == lead.CreatedSerial
}
