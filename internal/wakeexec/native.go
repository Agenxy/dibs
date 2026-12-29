// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package wakeexec

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/agenxy/dibs/internal/codexipc"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
)

// NativeOutcome distinguishes confirmed app input from cold queue admission.
// An unknown native result must not arm the command route's automatic retry.
type NativeOutcome struct {
	OK, Settled, NoRetry bool
	Disposition          string
	TurnID               string
	TurnOfferedAt        time.Time
	Detail               string
	// NoSocket keeps the unloaded route's app-return policy with no evidence of ownership.
	NoSocket bool
	// AppNotListening marks a native_failed outcome whose socket exists and
	// refused the connection: an app starting, stopping or restarting. A
	// caller that can see the app's process decides which; one that cannot
	// (the host bridge) takes the cold route as for any native_failed.
	AppNotListening bool
}

// DirectInputUnavailable reports that no app IPC listener could be reached.
func (out NativeOutcome) DirectInputUnavailable() bool {
	return out.NoSocket || out.AppNotListening
}

// QueueOnly is the queue route's delivery label when direct input was unavailable.
const QueueOnly = "queue_only"

// NativeEligible restricts replacement to the agent's own derived app and
// the canonical local queue shape. Config/profile overrides keep their route.
func NativeEligible(surface string, f Fields, argv []string) bool {
	thread, ok := queueTarget(argv)
	return surface == harnessenv.ChatGPTApp && ok && nativeQueueRoute(argv) &&
		core.LooksLikeThreadID(thread) && thread == f.Thread && argv[5] == f.Message
}

// ComposeNative carries names only over private app IPC, never over argv.
// Structured type/sender facts are composed on the recipient's machine;
// this channel carries neither an imperative nor anybody's message body.
func ComposeNative(f Fields) string {
	if f.MsgType == KindAppRestart {
		return f.Pending.AppendTo(Compose(f.MsgType))
	}
	if !nativeNoticeKind(f.MsgType) {
		return f.Pending.AppendTo(Compose(""))
	}
	if nativeSenderSlug(f.From) {
		return f.Pending.AppendTo("Dibs: new " + f.MsgType + " from " + f.From + ".")
	}
	return f.Pending.AppendTo("Dibs: new " + f.MsgType + ".")
}

// TryNative runs BEFORE any queue probe, lock, retained receipt or app opener.
// handled=false means the cold route should run. No-owner and proven
// before-input failures permit that; a possibly submitted input never can.
// Matched refusals remain explicit rather than overriding app admission.
func TryNative(surface string, f Fields, argv []string, fresh func() (string, error)) (NativeOutcome, bool) {
	return TryNativeContext(context.Background(), surface, f, argv, fresh)
}

// TryNativeContext lets the owning daemon cancel an in-flight app call at
// shutdown. The IPC client's own deadline still bounds other callers.
func TryNativeContext(
	ctx context.Context, surface string, f Fields, argv []string, fresh func() (string, error),
) (NativeOutcome, bool) {
	if !NativeEligible(surface, f, argv) {
		return NativeOutcome{}, false
	}
	if fresh == nil {
		fresh = func() (string, error) { return ComposeNative(f), nil }
	}
	r, err := codexipc.DeliverFresh(ctx, f.Thread, fresh)
	if errors.Is(err, codexipc.ErrNoSocket) {
		return NativeOutcome{Disposition: "unloaded", NoSocket: true}, false
	}
	if errors.Is(err, codexipc.ErrNoOwner) {
		return NativeOutcome{Disposition: "unloaded"}, false
	}
	if err != nil {
		if errors.Is(err, codexipc.ErrAppNotListening) {
			// Not a fault: an app starting, stopping or restarting. The caller
			// decides between waiting for it and the cold route, and logs which.
			return NativeOutcome{
				Disposition: "native_failed", Detail: "the app is not accepting connections; native input not sent",
				AppNotListening: true,
			}, false
		}
		if codexipc.BeforeInput(err) {
			slog.Warn("native app wake failed before input; using cold queue route", "agent", f.Agent,
				"err", err, "hint", "inspect the native app connection or protocol; cold delivery may open the chat")
			return NativeOutcome{
				Disposition: "native_failed", Detail: "native input not sent; using cold queue route",
			}, false
		}
		if errors.Is(err, codexipc.ErrRefused) {
			slog.Warn("native app wake not sent; bounded retry remains available", "agent", f.Agent,
				"err", err, "hint", "inspect the native app connection, protocol or refusal; no queue fallback will run")
			return NativeOutcome{
				Disposition: "not_sent", Detail: "native app input not accepted; bounded retry, no queue fallback",
			}, true
		}
		slog.Error("native app wake not confirmed; no retry or queue fallback", "agent", f.Agent,
			"err", err, "hint", "inspect the app IPC protocol and retry only after resolving the unknown outcome")
		return NativeOutcome{
			NoRetry: true, Disposition: "unknown",
			Detail: "native app input not confirmed; no retry or queue fallback",
		}, true
	}
	settled := r.Disposition == "settled"
	if !settled {
		slog.Info("native app accepted Dibs notice", "agent", f.Agent, "disposition", r.Disposition)
	}
	return NativeOutcome{OK: true, Settled: settled, Disposition: r.Disposition, TurnID: r.TurnID}, true
}
