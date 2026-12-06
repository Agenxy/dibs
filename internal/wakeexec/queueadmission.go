// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package wakeexec

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/paths"
)

type queueCommandOutcome struct {
	ok          bool
	out         []byte
	contended   bool
	unconfirmed bool
	observation QueueObservation
}

// RestartQueueOutcome distinguishes a confirmed queue/admission from lock
// contention, which proves no command was run and permits one bounded retry.
type RestartQueueOutcome struct {
	OK, Retryable, Deferred bool
	Observation             QueueObservation
}

// RunRestartQueue uses the same serialized native queue admission as ordinary
// wakes, but exposes only the one failure class safe to retry automatically.
func RunRestartQueue(argv []string, agent, dir string) RestartQueueOutcome {
	kind, recognised := "", false
	if nativeQueueRoute(argv) {
		kind, recognised = legacyWakeKind(argv[5])
	}
	if !recognised || kind != KindAppRestart {
		return RestartQueueOutcome{}
	}
	thread, valid := queueTarget(argv)
	if !valid {
		return RestartQueueOutcome{}
	}
	out := runQueuedCommand(argv, thread, agent, dir, Timeout, Grace)
	return RestartQueueOutcome{
		OK: out.ok, Retryable: out.contended,
		Deferred: out.observation.Admission == "deferred", Observation: out.observation,
	}
}

// acquireQueueAdmission takes the board-wide admission lock. A busy writer is
// contention, retried later; any other failure means the wake was not sent.
func acquireQueueAdmission(
	ctx context.Context, thread, agent string, timeout time.Duration, observation QueueObservation,
) (release func(), refused queueCommandOutcome, locked bool) {
	release, err := lockQueueAdmission(ctx, thread, timeout)
	if err == nil {
		return release, queueCommandOutcome{}, true
	}
	if errors.Is(err, context.DeadlineExceeded) {
		slog.Debug("app queue writer is busy; this wake will retry later", "agent", agent)
		return nil, queueCommandOutcome{contended: true, observation: observation}, false
	}
	slog.Warn("could not coordinate admission to the app queue; the wake was not sent",
		"agent", agent, "err", err, "hint", "retry after the other queue writer settles; "+
			"restore write access to the board data directory if it cannot be locked")
	return nil, queueCommandOutcome{observation: observation}, false
}

// runQueuedCommand serializes observe -> enqueue -> retain across the daemon
// and every bridge on this board. A process-local mutex allowed both writers
// to observe the same empty queue before either committed its item.
func runQueuedCommand(argv []string, thread, agent, dir string, timeout, grace time.Duration) queueCommandOutcome {
	return runQueuedCommandContext(context.Background(), argv, thread, agent, dir, timeout, grace)
}

func runQueuedCommandContext(
	ctx context.Context, argv []string, thread, agent, dir string, timeout, grace time.Duration,
) queueCommandOutcome {
	observation := QueueObservation{Admission: "not_attempted", Pending: "unknown", At: time.Now().UTC()}
	release, refused, locked := acquireQueueAdmission(ctx, thread, agent, timeout, observation)
	if !locked {
		return refused
	}
	defer release()
	generation := reconnectGeneration(thread)
	probe := observeQueueAdmission(ctx, argv, thread, &observation)
	if observation.ThreadState == "gone" {
		return queueCommandOutcome{observation: observation}
	}
	if !recoverRetainedQueue(ctx, thread, agent, probe, &observation) {
		if retained, stop := retainedQueueAdmission(thread, agent, generation, probe, observation); stop {
			return retained
		}
	}
	slog.Debug("admitting a wake to the app queue", "agent", agent, "observation_known", probe.known)
	queuedAt := time.Now().UTC()
	sent := queueNoticeAt(argv, queuedAt)
	ok, out, needsReceipt := runForOutResultContext(ctx, sent, agent, dir, timeout, grace)
	if needsReceipt {
		return observeRetainedQueueCommand(sent, thread, agent, out, observation)
	}
	if ok {
		retainQueueReceipt(thread, queueReceipt{QueuedAt: queuedAt, Generation: generation}, agent)
		observation.Admission = "accepted"
		observation.IssuedAt, observation.AgeSource = queuedAt, "local_admission"
		if observation.Recovery {
			observation.IssuedAt = queuedAt.Truncate(time.Second)
		}
	} else {
		observation.Admission = "failed"
		// -32603 alone also covers temporary thread-store failures. Only the
		// measured missing-rollout complaint naming THIS target is permanent.
		if missingQueueThread(argv, out) {
			observation.ThreadState = "gone"
		}
	}
	// Acceptance is not a post-admission list observation. Do not manufacture
	// pending=true from exit zero, even when the pre-admission list was empty.
	observation.At = time.Now().UTC()
	return queueCommandOutcome{ok: ok, out: out, observation: observation}
}

// A complete, dated backlog can be bypassed once per interruption. Record
// the attempt under the admission lock before invoking the queue executable,
// so an ambiguous outcome or a daemon restart cannot buy another enqueue.
func recoverRetainedQueue(ctx context.Context, thread, agent string, probe queueProbe, o *QueueObservation) bool {
	if !probe.known || !probe.pending || probe.newestIssuedAt.IsZero() || !core.LooksLikeThreadID(thread) {
		return false
	}
	turn := harnessenv.ReadRecentWakeTurn(ctx, thread, o.At)
	path := receiptPath(thread) + ".recovery"
	attempt := readReceiptFile(path).QueuedAt
	cutoff := queueRecoveryCutoff(o.At, turn.AbortedAt, queueAppRestartBefore(), attempt)
	if ctx.Err() != nil || !probe.issuedAt.Before(cutoff) {
		return false
	}
	o.Recovery = true
	freshPending := !probe.newestIssuedAt.Before(cutoff)
	if freshPending {
		// A newer input already covers the recovery. Observe that exact input
		// for follow-up rather than testing the item from the interrupted turn.
		o.IssuedAt = probe.newestIssuedAt
	}
	if turn.State == harnessenv.TurnInProgress || !attempt.Before(cutoff) {
		return false
	}
	if err := writeReceiptFile(path, queueReceipt{QueuedAt: cutoff}); err != nil {
		slog.Warn("could not record the interrupted wake's recovery attempt", "agent", agent, "err", err)
		return false
	}
	if freshPending {
		return false
	}
	slog.Info("recovering a queued wake retained across an interruption", "agent", agent, "interrupted_after", cutoff)
	return true
}

// The old row can outlive the abort and the replacement. The saved cutoff
// still applies in that case. Use whole seconds to match the wire timestamp.
func queueRecoveryCutoff(now, abort, restart, attempt time.Time) time.Time {
	cutoff := abort
	for _, seen := range []time.Time{restart, attempt} {
		if seen.After(cutoff) && !seen.After(now) {
			cutoff = seen
		}
	}
	return cutoff.Truncate(time.Second)
}

func retainedQueueAdmission(
	thread, agent, generation string, probe queueProbe, observation QueueObservation,
) (queueCommandOutcome, bool) {
	if probe.known && probe.pending {
		// A real app item wins over inference, including after a prompt,
		// receipt expiry or reconnect. Retain it for an unavailable next probe.
		r := readReceipt(thread)
		if r.QueuedAt.IsZero() {
			r.QueuedAt = time.Now().UTC()
		}
		r.Generation = generation
		retainQueueReceipt(thread, r, agent)
		slog.Info("existing Dibs wake retained in the app queue; enqueue suppressed, delivery unconfirmed", "agent", agent,
			"observation_known", true)
		observation.Admission, observation.Pending = "retained", "pending"
		return queueCommandOutcome{ok: true, observation: observation}, true
	}
	if probe.known {
		return queueCommandOutcome{}, false
	}
	// Prompt, reconnect, and elapsed age can change while probing. Read the
	// inference again at the decision, under this same queue admission lock.
	r := fallbackQueueReceipt(thread, time.Now())
	if r.QueuedAt.IsZero() || (probe.lastTurn != nil && !probe.lastTurn.Before(r.QueuedAt)) {
		return queueCommandOutcome{}, false
	}
	slog.Debug("app queue observation unknown; wake deferred on a recent receipt", "agent", agent,
		"receipt_at", r.QueuedAt)
	observation.Admission, observation.ReceiptAt = "deferred", r.QueuedAt
	return queueCommandOutcome{observation: observation}, true
}

func observeQueueAdmission(
	ctx context.Context, argv []string, thread string, observation *QueueObservation,
) queueProbe {
	var probe queueProbe
	if nativeQueueRoute(argv) {
		observation.ProbeBinary = argv[0]
		probe = observeQueueDetailContext(ctx, argv[0], thread)
		if !probe.known && probe.threadSource != QueueThreadExecSource && ctx.Err() == nil &&
			shouldCorroborateQueue(thread, probe.timedOut) {
			checked := corroborateQueueReceipt(ctx, argv[0], thread)
			if checked.threadSource == "" {
				checked.threadSource = probe.threadSource
			}
			probe = checked
		}
	}
	observation.At = time.Now().UTC()
	observation.ThreadSource = probe.threadSource
	observation.TurnActivity = probe.turnActivity
	if probe.lastTurn != nil {
		observation.LastTurnStartedAt = *probe.lastTurn
	}
	if probe.threadSource == QueueThreadExecSource {
		observation.ThreadState = "gone"
	}
	if !probe.issuedAt.IsZero() {
		observation.IssuedAt, observation.AgeSource = probe.issuedAt, "notice"
	}
	return probe
}

func shouldCorroborateQueue(thread string, timedOut bool) bool {
	// The app can hold a historical item even when this board has no receipt
	// for it. A timed-out read gets one bounded second look before admission.
	return timedOut || !fallbackQueueReceipt(thread, time.Now()).QueuedAt.IsZero()
}

func observeRetainedQueueCommand(
	argv []string, thread, agent string, out []byte, observation QueueObservation,
) queueCommandOutcome {
	probe := queueProbe{receipt: "notice_has_no_timestamp"}
	if nativeQueueRoute(argv) {
		if sentAt, known := noticeIssuedAt(argv[5]); known {
			// Exactly one read-only observation, and only after successful exit
			// with uncancelled context and ErrWaitDelay. Normal admission is unchanged.
			probe = observeQueueDetail(argv[0], thread, sentAt)
		}
	}
	observation.At = time.Now().UTC()
	if probe.known && probe.pending && probe.receipt == "matched" {
		observation.Admission, observation.Pending, observation.AgeSource = "accepted", "pending", "notice"
		observation.IssuedAt = probe.issuedAt
		// Keep the observed item in the delivery observation, not in the local
		// inference receipt file. Neither says that a turn started or mail was read.
		slog.Info("wake accepted by observed app queue item after incomplete output",
			"agent", agent, "item", probe.itemID, "issued_at", probe.issuedAt)
		return queueCommandOutcome{ok: true, out: out, observation: observation}
	}
	if probe.receipt == "" {
		probe.receipt = "observation_error"
	}
	observation.Admission = "unknown"
	slog.Warn("wake acceptance unknown after incomplete output", "agent", agent,
		"err", exec.ErrWaitDelay, "observation", probe.receipt,
		"hint", "ErrWaitDelay: inspect the app queue; observation="+probe.receipt+"; no retry or open fallback was attempted")
	return queueCommandOutcome{out: out, unconfirmed: true, observation: observation}
}

func missingQueueThread(argv []string, out []byte) bool {
	thread, ok := queueTarget(argv)
	return ok && strings.Contains(string(out), "no rollout found for thread id "+thread+" (code -32603)")
}

// The OS releases this lock on process exit. Never unlink it: replacing a
// locked inode would let the next writer lock a different file. Prompt and
// reconnect records remain separate and never wait for a queue command.
func lockQueueAdmission(parent context.Context, thread string, limit time.Duration) (func(), error) {
	path := receiptPath(thread) + ".lock"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// #nosec G304 -- receiptPath is the private DataDir plus a hashed thread.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(parent, limit)
	defer cancel()
	for {
		if err = paths.LockExclusive(f, false); err == nil {
			return func() { paths.Unlock(f); _ = f.Close() }, nil
		}
		if !paths.LockHeldElsewhere(err) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}
