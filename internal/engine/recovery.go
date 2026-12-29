// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// RecoverAgent never accepts a destination: the authenticated caller is the
// survivor. Preview, process observation and request admission share one trip.
func (e *Engine) RecoverAgent(ctx context.Context, token, from string, opt MergeOptions) (core.Result, error) {
	r, err := e.query(ctx, func() core.Result {
		res, fault := e.recoverLocked(token, from, opt)
		if fault != nil {
			return core.Result{"error": fault}
		}
		return res
	})
	if err != nil {
		return nil, err
	}
	if fault, ok := r["error"].(error); ok {
		return nil, fault
	}
	return r, nil
}

func (e *Engine) recoverLocked(token, from string, opt MergeOptions) (core.Result, error) {
	if len(from) > max(e.state.Limits.MaxIDBytes, e.state.Limits.MaxNameBytes) {
		return nil, &core.Error{
			Code: "E_TOO_LARGE", Msg: "source reference is too large",
			Hint: "use the source's exact id from the board",
		}
	}
	now := time.Now()
	survivor, refused := e.authObserve(token, now)
	if refused != nil {
		return nil, refused["error"].(error)
	}
	op := &core.Op{Kind: core.OpMergeAgents, To: from}
	if _, err := e.resolveAgentRefs(op); err != nil {
		return nil, err
	}
	from = op.To
	lead := e.state.Agents[e.state.RecoveryCoordinatorID(survivor)]
	if lead == nil {
		// The decision gives the existing corrective hint when a holder
		// exists but cannot supply independent consent.
		lead = e.state.Agents[e.state.CoordinatorID()]
	}
	if lead == nil {
		return nil, core.ErrNoCoordinator
	}
	plan, effect, err := e.recoveryPlan(from, survivor, lead, survivor.ID, false, now)
	if err != nil {
		return nil, err
	}
	if opt.DryRun {
		return plan, nil
	}
	if opt.Fence == "" || opt.Fence != plan["fence"] {
		return nil, recoveryStale()
	}
	return e.exec(&core.Op{
		Kind: core.OpSendMessage, Token: token, To: lead.ID, MsgType: core.MsgRequest,
		Body: plan["routing_effect"].(string), Recovery: effect,
	}, now)
}

// recoveryPlan is shared by both directions; it grants no read or ownership.
func (e *Engine) recoveryPlan(
	from string, survivor, lead *core.Agent, proposer string, shared bool, now time.Time,
) (core.Result, *core.RecoveryRequest, error) {
	if survivor == nil {
		return nil, nil, &core.Error{
			Code: "E_NO_AGENT", Msg: "survivor does not exist", Hint: "use its exact id from the board",
		}
	}
	effect := &core.RecoveryRequest{
		From: from, Into: survivor.ID, SurvivorCreated: survivor.CreatedSerial,
		CoordinatorCreated: lead.CreatedSerial,
	}
	if source := e.state.Agents[from]; source != nil {
		effect.SourceCreated = source.CreatedSerial
	}
	if shared {
		if _, _, err := e.sharedRecoveryDecision(effect, lead, now); err != nil {
			return nil, nil, err
		}
		effect.Fence = e.state.SharedRecoveryFence(effect, proposer)
	} else if _, err := e.recoveryDecision(effect, lead); err != nil {
		return nil, nil, err
	}
	if !shared {
		effect.Fence = e.state.CurrentRecoveryFence(effect, proposer, 0)
	}
	plan := e.state.MergePlan(from, survivor.ID, 0)
	plan["fence"] = effect.Fence
	plan["claims"] = len(plan["claims"].([]*core.Claim))
	plan["spaces"] = len(plan["spaces"].([]string))
	source := e.state.Agents[from]
	plan["inherited_declarations"] = len(source.Slots) + len(source.InheritedDeclarations)
	plan["existing_inherited_declarations"] = len(survivor.InheritedDeclarations)
	plan["inherited_limit"] = e.state.InheritedDeclarationLimit()
	plan["routing_effect"] = fmt.Sprintf(
		"After coordinator approval, new mail addressed to %s (id %s) routes to %s (id %s), "+
			"including after source retention. Existing owned mail also moves. Old declarations become inactive "+
			"inherited history; the survivor's current slots stay unchanged.",
		source.Name, source.ID, survivor.Name, survivor.ID)
	plan["credential_effect"] = "source-only credentials refuse with E_SEAT_MERGED; " +
		"only the survivor's own nonce opens the survivor"
	plan["coordinator"] = lead.ID
	return plan, effect, nil
}

// A prefixed fence explicitly selects a proposal, never a direct merge.
const recoveryProposalPrefix = "recovery:"

func (e *Engine) proposeRecoveryLocked(
	actor *core.Agent, token, from, into string, opt MergeOptions,
) (core.Result, error) {
	if !actor.IsCoordinator() {
		return nil, core.ErrNotCoordinator
	}
	now := time.Now()
	source := e.state.Agents[from]
	shared := source != nil && source.Status == core.StatusActive
	plan, effect, err := e.recoveryPlan(from, e.state.Agents[into], actor, actor.ID, shared, now)
	if err != nil {
		return nil, err
	}
	plan["fence"] = recoveryProposalPrefix + effect.Fence
	plan["mode"], plan["approval_by"] = "recovery_request", into
	plan["routing_effect"] = strings.ReplaceAll(plan["routing_effect"].(string),
		"After coordinator approval", "After the survivor consents with respond(approve)")
	if opt.DryRun {
		return plan, nil
	}
	if opt.Fence != plan["fence"] {
		return nil, recoveryStale()
	}
	return e.exec(&core.Op{
		Kind: core.OpSendMessage, Token: token, To: into, MsgType: core.MsgRequest,
		Body: plan["routing_effect"].(string), Recovery: effect,
	}, now)
}

func recoveryStale() error {
	return &core.Error{
		Code: "E_RECOVERY_STALE", Msg: "recovery inputs changed; nothing moved",
		Hint: "re-run recover_agent(dry_run:true), then recover_agent with the fresh fence to request again; " +
			"for coordinator recovery, preview merge_agents again (dry_run:true), then request again with that fresh fence",
	}
}

func (e *Engine) recoveryDecision(r *core.RecoveryRequest, coordinator *core.Agent) (*core.MergeActor, error) {
	if coordinator == nil || coordinator.Gone() || !coordinator.IsCoordinator() {
		return nil, core.ErrNotCoordinator
	}
	from, into := e.state.Agents[r.From], e.state.Agents[r.Into]
	if !recoveryIncarnations(r, from, into, coordinator) {
		return nil, recoveryStale()
	}
	if err := e.recoveryCustody(from, into, coordinator); err != nil {
		return nil, err
	}
	if from.Status == core.StatusActive {
		return nil, mergeProcessRefusal(from.ID,
			"ask an independent coordinator to preview merge_agents(dry_run:true) for a replacement "+
				"in the same process, or sign off the source")
	}
	evidence := e.mergeEvidence(from.ID)
	if !evidence.Known || evidence.Live {
		return nil, mergeProcessRefusal(from.ID, "recovery requires a dormant source and verified process absence; "+
			"if the source signed off, ask human to preview merge_agents")
	}
	sourceHost, survivorHost := "", ""
	if from.Agent != nil {
		sourceHost = e.canonicalHost(from.Agent.HostID)
	}
	if into.Agent != nil {
		survivorHost = e.canonicalHost(into.Agent.HostID)
	}
	evidence.Host = sourceHost
	if err := e.state.RecoveryEligibility(from.ID, into.ID, evidence, sourceHost, survivorHost); err != nil {
		return nil, err
	}
	return &core.MergeActor{
		ID: coordinator.ID, Created: coordinator.CreatedSerial, Authority: "coordinator", Evidence: evidence,
	}, nil
}

// Both request and approval use the ordinary production send/respond pipeline.
// No grant or mail read occurs when the survivor records consent.
func (e *Engine) prepareRecoveryEffect(op *core.Op, actor *core.Agent, now time.Time) error {
	if actor == nil {
		return nil
	}
	r, ignore, approving := op.Recovery, uint64(0), false
	if op.Kind == core.OpRespond && op.Disposition == "approve" {
		m := e.state.Messages[op.MsgSerial]
		if m != nil && m.To == actor.ID && !m.Terminal() {
			r, ignore, approving = m.Recovery, m.Serial, true
		}
	}
	if r == nil {
		return nil
	}
	coordinator, proposer, err := e.recoveryParties(op, actor, r, approving)
	if err != nil {
		return err
	}
	decision, window, err := e.recoveryEffectDecision(r, coordinator, proposer, now)
	if err != nil {
		return err
	}
	if !e.state.MatchesCurrentRecoveryFence(r, proposer, ignore) {
		return recoveryStale()
	}
	if approving {
		op.RecoveryActor = decision
		op.SharedRecoveryWindow = window
		op.RecoveryDeclarationTimes = map[string]time.Time{}
		from := e.state.Agents[r.From]
		for id, slot := range from.Slots {
			op.RecoveryDeclarationTimes[id] = e.declarationChangedAt(from, slot)
		}
	}
	return e.state.Admit(op)
}

func (e *Engine) recoveryEffectDecision(
	r *core.RecoveryRequest, coordinator *core.Agent, proposer string, now time.Time,
) (*core.MergeActor, *core.SharedRecoveryWindow, error) {
	if r.UsesSharedRecoveryFence() {
		if coordinator == nil || proposer != coordinator.ID || proposer == r.Into {
			return nil, nil, recoveryWrongHand()
		}
		return e.sharedRecoveryDecision(r, coordinator, now)
	}
	decision, err := e.recoveryDecision(r, coordinator)
	return decision, nil, err
}

func recoveryIncarnations(r *core.RecoveryRequest, from, into, coordinator *core.Agent) bool {
	return from != nil && into != nil && from.CreatedSerial == r.SourceCreated &&
		into.CreatedSerial == r.SurvivorCreated && coordinator.CreatedSerial == r.CoordinatorCreated
}

func (e *Engine) recoveryCustody(from, into, coordinator *core.Agent) error {
	if from.ID == e.humanRowLocked() || into.ID == e.humanRowLocked() ||
		from.ID == e.dibsRowLocked() || into.ID == e.dibsRowLocked() {
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "reserved identities cannot use recovery",
			Hint: "ask human to review the identity pair",
		}
	}
	// Distinct hands are required even for an admin acting as coordinator.
	// This is the existing recorded provenance rule, not cryptographic lineage.
	if coordinator.ID == into.ID || !coordinator.OtherHands(into) {
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "recovery needs approval by a distinct coordinator",
			Hint: "ask a coordinator from another recorded session, or ask human for a reviewed merge",
		}
	}
	return e.refuseCoordinatorSelfAdoption(coordinator, &core.Op{
		AdoptAuthorised: true, To: from.ID, Space: into.ID,
	})
}

func recoveryWrongHand() error {
	return &core.Error{
		Code: "E_NOT_PERMITTED", Msg: "recovery needs a typed proposal between survivor and coordinator",
		Hint: "use recover_agent, or ask the coordinator to preview merge_agents",
	}
}

// recoveryParties authenticates the two possible envelope directions without
// treating the coordinator's proposal as the survivor's consent.
func (e *Engine) recoveryParties(
	op *core.Op, actor *core.Agent, r *core.RecoveryRequest, approving bool,
) (*core.Agent, string, error) {
	coordinator := e.state.Agents[op.To]
	proposer := actor.ID
	switch {
	case approving:
		m := e.state.Messages[op.MsgSerial]
		proposer = m.From
		switch {
		case m.From == r.Into:
			coordinator = actor // survivor initiated
		case actor.ID == r.Into:
			coordinator = e.state.Agents[m.From] // coordinator proposed
		default:
			return nil, "", recoveryWrongHand()
		}
	case op.Kind != core.OpSendMessage:
		return nil, "", recoveryWrongHand()
	case actor.ID != r.Into:
		if op.To != r.Into {
			return nil, "", recoveryWrongHand()
		}
		coordinator = actor
	}
	return coordinator, proposer, nil
}
