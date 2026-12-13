// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/antigravity"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/wakeexec"
)

var prepareAntigravity = antigravity.Prepare

// Prepare requires one verified local desktop hub. Bound preflights to one
// subprocess for that hub, even when a restart makes many agents wake at once.
var antigravityPreflight = make(chan struct{}, 1)

func antigravityHarness(l *core.Agent) bool {
	harness := wakeHarness(l)
	return harness == antigravity.Harness || harness == antigravity.Client
}

func (e *Engine) isAntigravityOp(op *core.Op) bool {
	if op.Agent != nil && (op.Agent.Harness == antigravity.Harness || op.Agent.Harness == antigravity.Client) {
		return true
	}
	l := e.callerRow(op)
	return l != nil && antigravityHarness(l)
}

const antigravityUnbound = "Antigravity has not supplied a verified conversation on the local MCP bridge. " +
	"Check in from that desktop conversation."

const antigravityRoute = "antigravity_app"

// BindAntigravity records the app's attestation on authenticated local ingress.
// Its proof is the verified current conversation, never a PID or credential.
func (e *Engine) BindAntigravity(ctx context.Context, token, conversation string) {
	_, _ = e.query(ctx, func() core.Result {
		l := e.state.AgentByToken(token)
		if !e.localAntigravity(l) {
			return nil
		}
		if conversation != "" && (l.CurrentSession != conversation || !core.LooksLikeThreadID(conversation)) {
			return nil
		}
		_, _ = e.applyAndLedger(&core.Op{
			Kind: core.OpAntigravityBinding, Token: token, SessionID: conversation,
		}, time.Now())
		e.startAntigravityWatch(e.deliveryContext())
		return nil
	})
}

func (e *Engine) localAntigravity(l *core.Agent) bool {
	return l != nil && !l.Retired() && antigravityHarness(l) && !hostedHeadlessly(l) && !invitedAgent(l) &&
		l.Agent.HostID != "" && e.remoteHostOf(l) == ""
}

func (e *Engine) antigravityBinding(l *core.Agent) uint64 {
	if !e.localAntigravity(l) || !core.LooksLikeThreadID(l.CurrentSession) {
		return 0
	}
	return l.AntigravityBindingSerial
}

func joinedAntigravityBinding(l *core.Agent) uint64 {
	if l == nil || l.Retired() || !antigravityHarness(l) || hostedHeadlessly(l) || invitedAgent(l) ||
		(!core.LooksLikeThreadID(l.CurrentSession) || cwdOf(l) == "") {
		return 0
	}
	return l.AntigravityBindingSerial
}

func (e *Engine) antigravityPullOnlyNote(l *core.Agent, harness string) (string, bool) {
	if !antigravityHarness(l) {
		return "", false
	}
	if e.antigravityBinding(l) != 0 {
		if e.socketOwnsDelivery(l) {
			return "", false
		}
		return e.antigravityWakeNote(l, nil), true
	}
	if e.localCommandConfigured(harness) || e.mightReachOverSocket(l) {
		return "", false
	}
	return "Stored in the mailbox for " + l.ID + ". " + antigravityUnbound, true
}

// The send is already durable. A scheduled admission and the previous app
// observation are different facts, and the latter must match this binding.
func (e *Engine) antigravityWakeNote(l *core.Agent, m *core.Message) string {
	model := e.antigravityModelFor(l)
	if model.blocks(time.Now()) {
		return "Stored in the mailbox for " + l.ID + ". " + antigravityBlockedNote(model.failure)
	}
	why := ""
	if m != nil {
		why = e.sendWakeCauseNote(l, m)
	}
	note := why
	if note == "" {
		note = "Stored in the mailbox for " + l.ID + "."
	}
	pending := why == "" && e.antigravityWakeScheduled(l, m)
	if pending {
		note += " Wake delivery to its Antigravity conversation is in progress. App acceptance is unconfirmed."
	}
	last, observed := e.currentWakeDiagnostic(e.wakeDiagnosticTarget(l))
	if observed && last.Route == antigravityRoute {
		return note + antigravityLastWakeNote(last.Outcome)
	}
	if !pending && why == "" {
		note += " Wake status for its verified Antigravity conversation is unknown."
	}
	return note
}

func antigravityBlockedNote(observation antigravity.ConversationObservation) string {
	if observation.State == antigravity.ConversationQuota {
		return "The model quota is exhausted until " + wakeTime(observation.QuotaResetAt) + "."
	}
	return "The model is retrying its last request."
}

func (e *Engine) antigravityWakeScheduled(l *core.Agent, m *core.Message) bool {
	if !m.UnconsumedEnvelope() || e.wakeBursts[l.ID] == nil {
		return false
	}
	key := "mail:" + noticeKey(l.ID, m.Serial)
	return !e.commandWritten[key] && !e.nativeUnknown[key]
}

func antigravityLastWakeNote(outcome string) string {
	switch outcome {
	case "accepted":
		return " The app accepted the last Antigravity wake. Mail read status is unconfirmed."
	case "not_sent":
		return " The last Antigravity wake stopped before submission."
	case "settled":
		return " The last Antigravity wake was cancelled before submission."
	case "failed":
		return " The last Antigravity wake attempt failed."
	default:
		return " App acceptance of the last Antigravity wake is unknown."
	}
}

func (e *Engine) runAntigravityWake(plan *wakePlan, agent string) bool {
	ctx := e.deliveryContext()
	blocked, retry, err := e.inspectAntigravityWake(ctx, *plan, agent)
	if err != nil || blocked != antigravity.ConversationUnknown {
		plan.commandOutcome.NoRetry = true
		plan.nativeOutcome = &wakeexec.NativeOutcome{Disposition: string(blocked)}
		return false
	}
	if retry != 0 {
		plan.quotaRetry = retry
		plan.commandOutcome.NoRetry = true
	}
	// The descriptor, its credentials and the exact conversation are checked
	// outside the writer. Recheck the receiving incarnation and the original
	// mail after that I/O so a move or read can settle the plan before delivery.
	submit, err := e.prepareAntigravityNotice(ctx, *plan, agent)
	// Completion of the timed-out read-only preflight allows one fresh
	// verification of the same plan. Submission is never retried here.
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		submit, err = e.prepareAntigravityNotice(ctx, *plan, agent)
	}
	if err != nil {
		plan.commandOutcome.NoRetry = true
		plan.nativeOutcome = &wakeexec.NativeOutcome{Disposition: "not_sent"}
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) ||
			errors.Is(err, antigravity.ErrPreflightUnknown) {
			slog.Debug("Antigravity preflight did not establish reachability", "agent", agent, "err", err)
			return false
		}
		slog.Warn("Antigravity wake refused before submission", "agent", agent, "err", err, "hint", err.Error())
		e.contactAntigravityRefusal(*plan, agent)
		return false
	}
	if submit == nil {
		settleWakePlan(plan)
		return true
	}
	owed, err := e.antigravityWakeOwed(ctx, *plan, agent)
	if err != nil {
		plan.commandOutcome.NoRetry = true
		return false
	}
	if !owed {
		settleWakePlan(plan)
		return true
	}
	if err := submit(ctx, plan.fields.Message); err != nil {
		plan.commandOutcome.NoRetry = true
		slog.Warn("Antigravity wake acceptance is unknown", "agent", agent, "err", err)
		return false
	}
	plan.commandOutcome = wakeexec.CommandOutcome{OK: true}
	slog.Info("Antigravity app accepted a wake notice", "agent", agent)
	return true
}

// Waiting for the hub slot happens off the writer. The wait or a prior
// preflight may outlive the mail or its binding, so fence each new probe.
func (e *Engine) prepareAntigravityNotice(
	ctx context.Context, plan wakePlan, agent string,
) (func(context.Context, string) error, error) {
	select {
	case antigravityPreflight <- struct{}{}:
		defer func() { <-antigravityPreflight }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if owed, err := e.antigravityWakeOwed(ctx, plan, agent); !owed {
		return nil, err
	}
	return prepareAntigravity(ctx, plan.thread, plan.cwd)
}

func (e *Engine) antigravityWakeOwed(ctx context.Context, plan wakePlan, agent string) (bool, error) {
	res, err := e.query(ctx, func() core.Result {
		l := e.state.Agents[agent]
		model := e.antigravityModelFor(l)
		return core.Result{"owed": e.antigravityWakeMatches(plan, l) &&
			(!model.blocks(time.Now()) || quotaRetryMaySubmit(plan, l, model))}
	})
	return res["owed"] == true, err
}

func (e *Engine) antigravityWakeMatches(plan wakePlan, l *core.Agent) bool {
	return l != nil && e.antigravityBinding(l) == plan.antigravity && l.CurrentSession == plan.thread &&
		plan.cwd == cwdOf(l) && e.originalNativeWakeOwed(plan, l.ID)
}

// A configured route is not a reachable route after its actual preflight
// refused. Record contact through the ordinary replayable op, but only for
// still-unread mail covered by this exact activation's attempt. A read, move,
// withdrawal or binding replacement during preflight must settle it instead.
func (e *Engine) contactAntigravityRefusal(plan wakePlan, agent string) {
	_, _ = e.query(e.deliveryContext(), func() core.Result {
		l := e.state.Agents[agent]
		if e.antigravityBinding(l) != plan.antigravity || l.CurrentSession != plan.thread ||
			cwdOf(l) != plan.cwd || !e.originalNativeWakeOwed(plan, agent) {
			return nil
		}
		items := map[string]bool{}
		for _, key := range plan.commandKeys {
			items[key] = true
		}
		now := time.Now()
		for _, m := range e.state.Inbox(agent) {
			if !items["mail:"+noticeKey(agent, m.Serial)] || m.State != core.MsgStatePending || m.Consumed ||
				!m.ContactEligible() || !e.mailBelongsTo(m, l) || m.ContactEscalatedAt != 0 {
				continue
			}
			op := &core.Op{Kind: core.OpContactEscalate, MsgSerial: m.Serial}
			if e.state.Admit(op) == nil {
				if _, err := e.applyAndLedger(op, now); err != nil {
					slog.Error("could not record Antigravity refusal contact", "agent", agent, "err", err)
				}
			}
		}
		return nil
	})
}
