// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hookcustody"
)

// NativeHookCustody is the single saved credential read by verified local
// ingress. It is not accepted as tool arguments or subscription metadata.
type NativeHookCustody struct {
	Agent, Token, Nonce string
	Generation          uint64
}

type nativeHookView struct {
	agent, token, current, primary string
	created, generation            uint64
	view                           hookPresentation
}

// NativeHookPlan keeps selection and credit separate so ingress can recheck
// the native process and saved custody before any presentation is recorded.
type NativeHookPlan struct {
	session, event, host string
	saved                NativeHookCustody
	views                []nativeHookView
	output               core.Result
}

// PrepareNativeHook selects the ordinary primary plus, at most, the ONE
// current saved mailbox. Physical-session membership alone grants nothing.
func (e *Engine) PrepareNativeHook(
	ctx context.Context, session, event, host string, saved NativeHookCustody,
) (*NativeHookPlan, error) {
	var plan *NativeHookPlan
	_, err := e.query(ctx, func() core.Result {
		if ctx.Err() != nil {
			return nil
		}
		plan = e.prepareNativeHook(session, event, host, saved)
		return nil
	})
	return plan, err
}

func (e *Engine) prepareNativeHook(session, event, host string, saved NativeHookCustody) *NativeHookPlan {
	rows := e.nativeHookRows(session, host, saved)
	if rows == nil {
		return nil
	}
	plan := &NativeHookPlan{session: session, event: event, host: host, saved: saved}
	now := time.Now()
	for _, row := range rows {
		plan.views = append(plan.views, nativeHookView{
			agent: row.ID, token: row.Token, created: row.CreatedSerial, generation: row.CredentialGeneration,
			current: row.CurrentSession, primary: row.SessionID, view: e.nativeHookView(row, event, now),
		})
	}
	plan.output = e.boundNativeHook(plan)
	return plan
}

func (e *Engine) nativeHookRows(session, host string, saved NativeHookCustody) []*core.Agent {
	rows := []*core.Agent{}
	primary := e.state.AgentForHookOn(session, "", host)
	if primary != nil && primary.SessionIsCurrent(session) && !primary.Retired() {
		rows = append(rows, primary)
	}
	if saved.Token == "" {
		return rows
	}
	row := e.credentialAgent(saved.Token)
	if !e.savedHookRowMatches(row, session, host, saved) {
		return nil // no fallback to a different mailbox on uncertain custody
	}
	if primary == nil || primary.ID != row.ID {
		rows = append(rows, row)
	}
	return rows
}

func (e *Engine) savedHookRowMatches(row *core.Agent, session, host string, saved NativeHookCustody) bool {
	return row != nil && row.ID == saved.Agent && !row.Retired() &&
		row.CredentialGeneration == saved.Generation && row.Agent != nil &&
		row.Agent.HostID == host && host == e.HostID() &&
		(row.SessionIsCurrent(session) || row.SessionIsCurrent(hookcustody.ReplacementSession(session, saved.Nonce)))
}

func (e *Engine) nativeHookView(row *core.Agent, event string, now time.Time) hookPresentation {
	if event == "UserPromptSubmit" {
		return e.passiveMailboxDigest(row, now)
	}
	quoteBudget := mailQuoteBudget
	mail, fyis := e.freshMailPresentation(row.ID, now, &quoteBudget)
	announcements, announcementKeys := e.dueAnnouncements(row.ID)
	notices, noticeKeys, outcomes := e.dueNoticeLinesBudget(row.ID, &quoteBudget)
	fresh, blocked := hookWakeTerms(len(fyis), len(announcements), e.situationalCount(len(notices)),
		e.dueBlockingNotices(row.ID), e.somebodyIsWaiting(row.ID))
	fresh, blocked = e.hookDeliveryCauses(row, event, now, fresh, blocked)
	if !e.deliverToModel(event, fresh, blocked, false) {
		if event == "SessionStart" {
			return e.passiveMailboxDigest(row, now)
		}
		return hookPresentation{}
	}
	return hookPresentation{
		text: e.mailDigest(row.ID, mail, announcements, notices), mail: fyis,
		notices: noticeKeys, announcements: announcementKeys, outcomes: outcomes,
	}
}

func (e *Engine) nativeHookOutput(plan *NativeHookPlan) core.Result {
	out := core.Result{}
	var text []string
	for _, item := range plan.views {
		if item.view.text != "" {
			view := item.view
			status := e.hookPendingStatus(plan.event, item.agent, presentedMailKeys(item.agent, view.mail),
				view.announcements, view.notices)
			text = append(text, "Dibs mailbox "+item.agent+":\n"+status.AppendTo(view.text))
		}
	}
	if len(text) != 0 {
		addDelivery(out, plan.event, strings.Join(text, "\n\n"))
	}
	return out
}

func (e *Engine) boundNativeHook(plan *NativeHookPlan) core.Result {
	out := e.nativeHookOutput(plan)
	if nativeHookFits(out) {
		return out
	}
	for i := range plan.views {
		item := &plan.views[i]
		// Reserve references for both mailboxes. Omitted items keep their
		// original freshness; no independent per-mailbox budget is spent.
		view := item.view
		view.mail = view.mail[:min(8, len(view.mail))]
		view.announcements = view.announcements[:min(8, len(view.announcements))]
		view.notices = view.notices[:min(8, len(view.notices))]
		item.view = e.hookPointerView(item.agent, view)
	}
	out = e.nativeHookOutput(plan)
	if !nativeHookFits(out) {
		return nil // never credit a result a harness cannot receive inline
	}
	return out
}

func nativeHookFits(out core.Result) bool {
	raw, err := json.Marshal(out)
	return err == nil && len(raw) < fyiResultBytes // reserve the command's newline
}

// PresentNativeHook commits only an unchanged plan after off-writer ingress
// revalidation. A changed mailbox or expired request defers all
// items to a later hook instead of crediting a stale projection.
func (e *Engine) PresentNativeHook(ctx context.Context, plan *NativeHookPlan) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		if plan == nil || plan.output == nil || ctx.Err() != nil {
			return nil
		}
		fresh := e.prepareNativeHook(plan.session, plan.event, plan.host, plan.saved)
		if fresh == nil || !slices.EqualFunc(plan.views, fresh.views, sameNativeHookView) {
			return nil
		}
		now := time.Now()
		for _, item := range plan.views {
			row := e.state.Agents[item.agent]
			e.noteHookAlive(row)
			e.noteHookFor("poll", row, "", plan.host)
			e.notePromptFrom(row.ID, plan.event)
			logical := row.CurrentSession
			if logical == "" {
				logical = row.SessionID
			}
			e.noteTurnState(row, logical, plan.event)
			e.noteBoardHook(row, logical, plan.event)
			if item.view.text == "" {
				continue
			}
			if err := e.creditHookPresentation(row, plan.event, item.view, now); err != nil {
				return core.Result{"error": err}
			}
			e.noteDeliveringHook(row, plan.event, now)
		}
		return plan.output
	})
}

func sameNativeHookView(a, b nativeHookView) bool {
	return a.agent == b.agent && a.token == b.token && a.created == b.created && a.generation == b.generation &&
		a.current == b.current && a.primary == b.primary && a.view.text == b.view.text &&
		slices.Equal(a.view.mail, b.view.mail) && slices.Equal(a.view.notices, b.view.notices) &&
		slices.Equal(a.view.announcements, b.view.announcements) &&
		slices.Equal(a.view.pointerIdentities, b.view.pointerIdentities) && maps.Equal(a.view.outcomes, b.view.outcomes)
}
