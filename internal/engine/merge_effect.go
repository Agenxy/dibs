// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"

	"github.com/agenxy/dibs/internal/core"
)

// Both ordinary sends and human approvals enter here on the writer, before
// applying any part of the requested transition. A stale approval stays open.
func (e *Engine) prepareMergeEffect(op *core.Op, actor *core.Agent) error {
	if actor == nil {
		return nil
	}
	if op.Kind == core.OpSendMessage && op.Merge != nil && e.state.HasIdentifiedSend(actor.ID, op.OpID) {
		return nil // applySend verifies the original, complete digest; no second effect
	}
	effect, ignore, approving := e.mergeEffectFor(op, actor)
	if effect == nil {
		return nil
	}
	if approving && actor.ID != e.humanIdentityLocked() {
		return &core.Error{
			Code: "E_NOT_PERMITTED", Msg: "only the human may approve a merge effect",
			Hint: "send the typed merge request to human; no role grant or terminal command is required",
		}
	}
	if err := e.state.MergeSafety(effect.From, effect.Into); err != nil {
		return err
	}
	evidence := e.mergeEvidence(effect.From)
	if err := e.mergeProcessSafe(effect.From, effect.Into, evidence); err != nil {
		return err
	}
	if changes := e.state.MergeApprovalChanges(effect, ignore); len(changes) > 0 {
		if approving {
			return e.staleMergeApproval(effect, ignore, actor, changes)
		}
		return mergeStale()
	}
	if approving {
		op.MergeActor = &core.MergeActor{ID: actor.ID, Created: actor.CreatedSerial, Authority: "human", Evidence: evidence}
		op.MergeAdoptions = e.state.PendingMergeAdoptions(effect.From, effect.Into)
	}
	return e.state.Admit(op)
}

func (e *Engine) mergeEffectFor(op *core.Op, actor *core.Agent) (*core.MergeRequest, uint64, bool) {
	if op.Kind == core.OpSendMessage {
		return op.Merge, 0, false
	}
	if op.Kind != core.OpRespond || op.Disposition != "approve" {
		return nil, 0, false
	}
	m := e.state.Messages[op.MsgSerial]
	if m == nil || m.To != actor.ID || m.Terminal() {
		return nil, 0, false
	}
	return m.Merge, m.Serial, m.Merge != nil
}

// Native, relay and board approvals all display the error message. Give them
// the current projected effect in that message and leave the request pending
// so a fresh decision is needed for the changed inputs.
func (e *Engine) staleMergeApproval(
	effect *core.MergeRequest, ignore uint64, actor *core.Agent, changes []string,
) error {
	plan := e.state.MergePlan(effect.From, effect.Into, ignore)
	e.mergeCredentialPreview(plan, actor, effect.Into)
	mail := 0
	for _, states := range plan["messages"].(map[string]map[string]int) {
		for _, count := range states {
			mail += count
		}
	}
	return &core.Error{
		Code: "E_MERGE_STALE",
		Msg: fmt.Sprintf(
			"%s changed. Fresh preview would merge %s into %s and move %d messages, including %d queued work requests, "+
				"with %d outgoing rewrites, %d claims and %d space memberships. "+
				"The source has %d declarations and the survivor has %d. %d nonce mappings would move. %s. "+
				"Use Preview merge on the board or ask the sender for a replacement approval.",
			strings.Join(changes, ", "), effect.From, effect.Into, mail, plan["owed_requests"],
			plan["outgoing_rewrites"], len(plan["claims"].([]*core.Claim)), len(plan["spaces"].([]string)),
			plan["source"].(core.Result)["declarations"], plan["survivor"].(core.Result)["declarations"],
			plan["nonce_mappings"], plan["credential_effect"],
		),
		Hint: fmt.Sprintf("preview merge_agents(agent:%q, into:%q, dry_run:true) and review it before approving",
			effect.From, effect.Into),
	}
}
