// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

type sendReceiptKey struct{}

// Only direct client sends own a bounded transport receipt; daemon notices
// also create messages but have no pending client response to complete.
func capturesSendReceipt(kind string) bool {
	return kind == core.OpSendMessage || kind == core.OpServiceNotify
}

type sendAttemptKey struct{}

// SendAttempt records only timings and the writer admission boundary. The
// deadline and writer decide admission under one lock: either the writer owns
// the request, or the deadline closes the gate and the writer must discard it.
type SendAttempt struct {
	mu        sync.Mutex
	admitted  bool
	abandoned bool
	started   map[string]time.Time
	durations map[string]time.Duration
}

func (a *SendAttempt) maySubmit() bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.abandoned
}

// admitToWriter is the writer's first act after receiving a request. It makes
// ownership atomic with the deadline's abandonment decision.
func (a *SendAttempt) admitToWriter() bool {
	if a == nil {
		return true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.abandoned {
		return false
	}
	a.admitted = true
	return true
}

// AbandonBeforeWriter is the only negative receipt the bounded transport can
// prove. If the writer got there first, the result remains uncertain until a
// durable receipt arrives.
func (a *SendAttempt) AbandonBeforeWriter() bool {
	if a == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.admitted {
		return false
	}
	a.abandoned = true
	return true
}

// StartStage records a privacy-safe duration for a slow-send diagnostic. The
// caller may snapshot an in-progress stage at its response deadline.
func (a *SendAttempt) StartStage(stage string) func() {
	if a == nil {
		return func() {}
	}
	a.mu.Lock()
	if a.started == nil {
		a.started = make(map[string]time.Time)
	}
	a.started[stage] = time.Now()
	a.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			a.StopStage(stage)
		})
	}
}

// StopStage may be called by the writer after the HTTP goroutine started the
// receipt clock. It is harmless when admission failed before any receipt.
func (a *SendAttempt) StopStage(stage string) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if started, ok := a.started[stage]; ok {
		if a.durations == nil {
			a.durations = make(map[string]time.Duration)
		}
		a.durations[stage] += time.Since(started)
		delete(a.started, stage)
	}
}

// StageDurations copies completed and active timings without exposing request
// content, identities, paths or op ids.
func (a *SendAttempt) StageDurations() map[string]time.Duration {
	result := make(map[string]time.Duration)
	if a == nil {
		return result
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for stage, duration := range a.durations {
		result[stage] = duration
	}
	for stage, started := range a.started {
		result[stage] += time.Since(started)
	}
	return result
}

// WithSendReceipt lets a bounded transport retain the acceptance receipt even
// when presentation or advisory work has not finished. Only the original
// writer publishes it, after persistence returned successfully. It carries
// no live state, and receiving it says nothing about recipient delivery.
func WithSendReceipt(ctx context.Context) (context.Context, <-chan core.Result, *SendAttempt) {
	receipt := make(chan core.Result, 1)
	attempt := &SendAttempt{}
	ctx = context.WithValue(ctx, sendReceiptKey{}, receipt)
	return context.WithValue(ctx, sendAttemptKey{}, attempt), receipt, attempt
}

func sendReceiptFrom(ctx context.Context) chan core.Result {
	receipt, _ := ctx.Value(sendReceiptKey{}).(chan core.Result)
	return receipt
}

func sendAttemptFrom(ctx context.Context) *SendAttempt {
	attempt, _ := ctx.Value(sendAttemptKey{}).(*SendAttempt)
	return attempt
}

func captureSendReceipt(receipt chan core.Result, res core.Result) {
	if receipt == nil || res["ok"] != true || res["msg_serial"] == nil {
		return
	}
	// These values are scalars (deadline is a time.Time), not pointers into
	// the writer's maps. In particular do not copy the fold's sleeping note:
	// it is not a measured wake route, and later decorators replace it.
	copy := core.Result{"ok": true, "msg_serial": res["msg_serial"]}
	for _, key := range []string{"deadline", "deduplicated"} {
		if value, ok := res[key]; ok {
			copy[key] = value
		}
	}
	select {
	case receipt <- copy:
	default:
	}
}

// Both notes are derived inside the request that accepted the send, with no
// second authentication or writer submission after its receipt. The caller's
// token and recipient reference have already passed normal ingress.
func (e *Engine) sendAdvisories(op *core.Op, res core.Result, now time.Time) {
	if op.Kind != core.OpSendMessage || res == nil {
		return
	}
	done := beginSendStage(op, "advisories")
	defer done()
	route, _ := res["human_route"].(string)
	if route == "desktop" || route == "relay" {
		delete(res, "note")
	} else {
		e.sendAgentAdvisories(op.To, res, now)
	}
	if actor := e.state.AgentByToken(op.Token); actor != nil {
		if note := unansweredNote(e.state, actor.ID, op.To, now); note != "" {
			res["unanswered"] = note
		}
	}
}

func (e *Engine) sendAgentAdvisories(to string, res core.Result, now time.Time) {
	serial, _ := res["msg_serial"].(uint64)
	agent, message := e.state.Agents[to], e.state.Messages[serial]
	if model := e.antigravityModelView(agent, now); model != nil {
		res["antigravity_wake"] = model
	}
	view := e.sendQueueWakeView(agent, message, now)
	if view != nil {
		res["queue_wake"] = view
	}
	if outcome, ok := view["outcome"].(string); ok {
		note := "Stored in the mailbox for " + agent.ID + ". " + outcome + "."
		if view["admission"] != nil && view["turn_started_at"] == nil {
			note += " Queue admission does not confirm a started turn or read mail."
		}
		res["note"] = note
	} else if view["native_delivery"] == "in_progress" {
		res["note"] = "Stored in the mailbox for " + agent.ID + ". " + queueWakeNote(view)
	} else if !e.addClosedClaudeSendResult(agent, message, res) {
		if note := e.sendDeliveryNote(agent, message); note != "" {
			res["note"] = note
		}
	}
	if warn := e.unwakeableRecipientWarning(agent); warn != "" {
		res["unwakeable"] = warn
	}
	if view["scope"] == "previous" {
		note, _ := res["note"].(string)
		if view["outcome"] != nil {
			res["note"] = "The reported turn failure occurred before this message. " + note
		} else {
			res["note"] = "The queue details describe an earlier wake, before this message. " + note
		}
	}
}

// Begin as well as completion is logged, so a stuck stage names itself. Debug
// only: no body, token, participant name, op_id or filesystem path is logged.
func beginSendStage(op *core.Op, stage string) func() {
	if op == nil || op.Kind != core.OpSendMessage {
		return func() {}
	}
	started := time.Now()
	slog.Debug("send stage", "stage", stage, "event", "begin")
	var once sync.Once
	return func() {
		once.Do(func() {
			slog.Debug("send stage", "stage", stage, "event", "complete", "elapsed", time.Since(started))
		})
	}
}

// unwakeableRecipientWarning tells the SENDER, in its own field, that the row
// its mail reached is bound only to a cloud-exec Codex thread and nothing will
// wake it.
//
// A field of its own because the note above is chosen from several routes and
// can be replaced by queue or scope wording; this fact must survive all of
// them. And addressed to the sender: the binding remedy in the note is for the
// RECIPIENT (re-register from a local thread), which a sender cannot act on.
// What a sender can do is address a namesake that can be woken, so name it.
// The mail is still stored: advisory, never refused (PHILOSOPHY rule 4).
func (e *Engine) unwakeableRecipientWarning(l *core.Agent) string {
	if l == nil || l.Retired() || surfaceOf(l) != harnessenv.ChatGPTCloudExec {
		return ""
	}
	warn := "Stored, but " + l.ID + " is bound only to a cloud-environment Codex thread, which Dibs " +
		"cannot wake: this waits until that agent calls inbox or check_in on its own."
	if others := e.reachableNamesakes(l); len(others) > 0 {
		warn += " " + joinIDs(others) + " also answer" + plural(len(others)) + " to this name and can be woken: " +
			"if that is who you meant, send to it by id and withdraw this one with " +
			"respond(msg_serial, disposition:\"withdraw\")."
	} else {
		warn += " To reach whoever holds this seat now, ask the coordinator which row it is and send by id."
	}
	return warn
}

func joinIDs(ids []string) string {
	return strings.Join(ids, ", ")
}

func plural(n int) string {
	if n == 1 {
		return "s"
	}
	return ""
}
