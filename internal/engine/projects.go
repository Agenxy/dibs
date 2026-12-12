// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// ListProjects returns the current charter directory to an authenticated agent.
func (e *Engine) ListProjects(ctx context.Context, token string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if _, refused := e.authObserve(token, time.Now()); refused != nil {
			return refused
		}
		return core.Result{"ok": true, "projects": e.state.ProjectDirectory(), "linked_boards": e.linkedDirectory()}
	})
}

func (e *Engine) prepareProjectIngress(op *core.Op) error {
	op.ProjectActorHuman = false
	op.ProjectAssignment = ""
	op.ProjectPower = false
	if op.ProjectID != "" {
		if actor := e.state.AgentByToken(op.Token); actor != nil {
			op.ProjectActorHuman = e.isTheHuman(actor.ID)
		}
	}
	if op.Kind == core.OpProjectNotified || op.Kind == core.OpProjectLeaveRequest {
		return &core.Error{
			Code: "E_FORBIDDEN", Msg: "only dibs issues charter notices",
			Hint: "call list_projects to review the current charter",
		}
	}
	if op.Kind == core.OpSendMessage && len(e.state.Projects) != 0 {
		human := e.humanRowLocked()
		actor := e.state.AgentByToken(op.Token)
		op.ProjectMailHuman = op.To == core.HumanActor || human != "" &&
			(op.To == human || actor != nil && actor.ID == human)
		op.ProjectAssignment = e.state.ProjectAssignment(op)
	}
	if op.Kind != core.OpProjectCreate {
		return nil
	}
	for i, ref := range op.ProjectManagers {
		id, ambiguous := e.nameAliases.Resolve(e.state, ref, false)
		if len(ambiguous) != 0 {
			return core.ErrAmbiguousAgent(ref, ambiguous)
		}
		if id != "" {
			op.ProjectManagers[i] = id
		}
	}
	return nil
}

// The same writer handles publication and notice receipts. A crash between
// them leaves an owed notice; a full mailbox leaves the cursor untouched.
func (e *Engine) deliverProjectNotices(id string, now time.Time) {
	pending := e.state.PendingProjectNotices(id)
	if len(pending) == 0 {
		return
	}
	row := e.state.Agents[e.dibsRowLocked()]
	if row == nil || row.Token == "" || row.Status != core.StatusActive {
		res, err := e.exec(dibsRegistration(), now)
		_, tok, err := dibsRegistrationResult(res, err)
		if err != nil {
			return
		}
		row = e.state.AgentByToken(tok)
	}
	count := 0
	for _, op := range pending {
		op.Token = row.Token
		if e.state.Admit(op) != nil {
			continue
		}
		if _, err := e.applyAndLedger(op, now); err == nil {
			count++
		}
		if count == 16 {
			break // leave the rest for the normal sweep
		}
	}
}
