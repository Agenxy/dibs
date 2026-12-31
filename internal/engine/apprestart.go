// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"log/slog"
	"runtime"
	"sort"
	"sync/atomic"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

// SetAppRestartDefaults installs the operator's config, beneath the ledgered
// coordinator override. App restart delivery is independent of mail.
func (e *Engine) SetAppRestartDefaults(window, interval time.Duration, windowInFile, intervalInFile bool) {
	e.restartResumeDefault = window
	e.restartIntervalDefault = interval
	e.restartResumeFromFile = windowInFile
	e.restartIntervalFromFile = intervalInFile
}

func (e *Engine) appRestartSettings() (time.Duration, time.Duration) {
	window, interval := e.restartResumeDefault, e.restartIntervalDefault
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if s, ok := e.state.RestartSettings[core.RestartResumeSetting]; ok {
		window, _ = time.ParseDuration(s.Value) // admitted before ledger append
	}
	if s, ok := e.state.RestartSettings[core.RestartIntervalSetting]; ok {
		interval, _ = time.ParseDuration(s.Value)
	}
	return window, interval
}

// Two matching process observations reject transient ps races. Unknown and
// absent are never a transition to a new running incarnation. A daemon restart
// establishes a fresh baseline: delivery across daemon downtime is best effort.
type appEpochWatch struct {
	previous, sample string
	streak           int
	before           []restartCandidate
	previousSeen     time.Time
}

// Tests replace only this process-observation edge. Production always uses
// the bounded typed process observation; the watcher and every delivery recheck still
// enter through the same path when an app epoch changes. Atomic replacement
// keeps test teardown safe while the watcher goroutine is winding down.
var appRestartEpoch = func() *atomic.Value {
	v := new(atomic.Value)
	var probe func() (string, bool)
	if runtime.GOOS == "darwin" {
		probe = harnessenv.ChatGPTAppEpoch
	}
	v.Store(probe)
	return v
}()

func currentAppRestartEpoch() (string, bool) {
	probe := appRestartEpoch.Load().(func() (string, bool))
	if probe == nil {
		return "absent", true
	}
	return probe()
}

func (e *Engine) watchAppRestarts(ctx context.Context) {
	// Both observations look for the macOS ChatGPT executable. A Linux
	// hub learns joined Macs' app epochs from their host bridges.
	if appRestartEpoch.Load().(func() (string, bool)) == nil &&
		wakeAppLifetimeProbe.Load().(func() harnessenv.WakeAppLifetime) == nil {
		return
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	var watch appEpochWatch
	for {
		// Reuse this existing process-observation cadence, not a new timer.
		// The writer consumes metadata only, never a process-table read.
		e.observeWakeAppLifetime()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		// Always observed, whatever the restart-notice setting: loading the
		// agents' threads after a restart (afterAppReturn) is what stops their
		// mail from moving the person's window, and it needs the transition.
		// With notices off, observeAppRestart writes nothing and plans nothing.
		epoch, known := currentAppRestartEpoch()
		if err := watch.observe(ctx, e, epoch, known); err != nil && ctx.Err() == nil {
			slog.Warn("app-restart observation was not recorded", "err", err)
		}
	}
}

func (w *appEpochWatch) observe(ctx context.Context, e *Engine, epoch string, known bool) error {
	if !known || epoch == "absent" {
		w.sample, w.streak = "", 0
		return nil
	}
	if epoch != w.sample {
		w.sample, w.streak = epoch, 1
		return nil
	}
	w.streak++
	if w.streak < 2 {
		return nil
	}
	observedAt := time.Now().UTC()
	if epoch == w.previous {
		// Last known state WHILE the old app ran, never after replacement.
		_, err := e.query(ctx, func() core.Result {
			w.before = e.snapshotAppRestart(observedAt)
			return core.Result{"ok": true}
		})
		if err == nil {
			w.previousSeen = observedAt
		}
		return err
	}
	result, err := e.query(ctx, func() core.Result {
		plans, interval, applyErr := e.observeAppRestart(w.previous, epoch, observedAt, w.before)
		if applyErr != nil {
			return core.Result{"error": applyErr}
		}
		return core.Result{"plans": plans, "interval": interval}
	})
	if err != nil {
		return err
	}
	if w.previous == "" {
		e.appSettled.Store(epoch) // the app Dibs found running: its threads are as the person left them
	} else {
		if err := wakeexec.NoteQueueAppRestart(w.previousSeen); err != nil {
			slog.Warn("app restart boundary could not be saved for queue recovery", "err", err)
		}
		go e.afterAppReturn(ctx, epoch, result["plans"].([]wakePlan), result["interval"].(time.Duration))
	}
	w.previous, w.before, w.previousSeen = epoch, nil, observedAt
	return nil
}

type restartCandidate struct {
	notice   core.RestartNotice
	plan     wakePlan
	activity time.Time
}

// The only test seam for restart queue admission. The integration guard enters
// sendRestartQueue and replaces the external queue command, not the shared
// app-open path that follows confirmed admission.
var restartQueue = wakeexec.RunRestartQueue

// snapshotAppRestart runs on the writer loop while the known app epoch still
// owns the process. It reads state only; no ledger entry on every tick.
func (e *Engine) snapshotAppRestart(now time.Time) []restartCandidate {
	window, _ := e.appRestartSettings()
	if window <= 0 {
		return nil
	}
	ids := make([]string, 0, len(e.state.Agents))
	for id := range e.state.Agents {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []restartCandidate
	for _, id := range ids {
		if candidate, ok := e.restartCandidateFor(e.state.Agents[id], now, window); ok {
			out = append(out, candidate)
		}
	}
	return out
}

func (e *Engine) restartCandidateFor(l *core.Agent, now time.Time, window time.Duration) (restartCandidate, bool) {
	if l == nil || l.Retired() || surfaceOf(l) != harnessenv.ChatGPTApp || e.remoteHostOf(l) != "" {
		return restartCandidate{}, false
	}
	thread := threadIDOf(l)
	if thread == "" {
		return restartCandidate{}, false
	}
	activity, source := e.lastEvidenceWithSource(l)
	if source == "boot_grace" {
		activity = l.LastCoordination
	}
	if activity.IsZero() || activity.After(now) || now.Sub(activity) > window {
		return restartCandidate{}, false
	}
	plan, ok := e.appRestartPlan(l, thread)
	if !ok {
		return restartCandidate{}, false
	}
	notice := core.RestartNotice{
		AgentID: l.ID, CreatedSerial: l.CreatedSerial,
		Slots: restartSlotRefs(l.Slots),
	}
	return restartCandidate{notice: notice, plan: plan, activity: activity}, true
}

func restartSlotRefs(slots map[string]core.Slot) []core.RestartSlotRef {
	slotIDs := make([]string, 0, len(slots))
	for id := range slots {
		slotIDs = append(slotIDs, id)
	}
	sort.Strings(slotIDs)
	refs := make([]core.RestartSlotRef, 0, len(slots))
	for _, id := range slotIDs {
		if slot := slots[id]; slot.Text != "" {
			refs = append(refs, core.RestartSlotRef{ID: id, UpdatedSerial: slot.UpdatedSerial})
		}
	}
	return refs
}

func (e *Engine) observeAppRestart(
	previous, epoch string, now time.Time, before []restartCandidate,
) ([]wakePlan, time.Duration, error) {
	window, interval := e.appRestartSettings()
	if window <= 0 {
		return nil, interval, nil
	}
	op := &core.Op{
		Kind: core.OpAppRestartObserved, RestartEpoch: epoch,
		RestartBaseline: previous == "", RestartObservedAt: now,
	}
	var plans []wakePlan
	if previous != "" && previous != epoch {
		for _, candidate := range before {
			if !e.eligibleRestartCandidate(candidate, now, window) {
				continue
			}
			op.RestartNotices = append(op.RestartNotices, candidate.notice)
			if len(candidate.plan.argv) > 0 {
				plans = append(plans, candidate.plan)
			}
		}
	}
	if err := e.state.Admit(op); err != nil {
		return nil, interval, err
	}
	if _, err := e.applyAndLedger(op, now); err != nil {
		return nil, interval, err
	}
	for i := range plans {
		e.resetCommandIncarnation(plans[i].agent, "restart:"+epoch)
		plans[i].commandEpoch = e.commandEpoch[plans[i].agent]
	}
	return plans, interval, nil
}

func (e *Engine) eligibleRestartCandidate(c restartCandidate, now time.Time, window time.Duration) bool {
	l := e.state.Agents[c.notice.AgentID]
	if l == nil || l.Retired() || l.CreatedSerial != c.notice.CreatedSerial {
		return false
	}
	if surfaceOf(l) != harnessenv.ChatGPTApp || e.remoteHostOf(l) != "" {
		return false
	}
	if c.activity.After(now) || now.Sub(c.activity) > window {
		return false
	}
	return c.plan.thread != "" && threadIDOf(l) == c.plan.thread
}

func (e *Engine) appRestartPlan(l *core.Agent, thread string) (wakePlan, bool) {
	e.wakers.mu.Lock()
	defer e.wakers.mu.Unlock()
	cmd := e.commandFor(l)
	// Nothing arbitrary, no fallback command, no remote bridge, no socket.
	if !wakeexec.NativeQueueTemplate(cmd.argv) {
		return wakePlan{}, false
	}
	f := wakeexec.Fields{
		Thread: thread, Agent: l.ID, MsgType: wakeexec.KindAppRestart,
		Pending: e.mailboxPendingStatus(l.ID),
	}
	f.Message = f.Pending.AppendTo(wakeexec.Compose(wakeexec.KindAppRestart))
	return wakePlan{
		argv: f.Apply(cmd.argv), thread: thread, agent: l.ID, cwd: cwdOf(l),
		fields: f, nativeOutcome: new(wakeexec.NativeOutcome), createdSerial: l.CreatedSerial, session: wakeSessionOf(l),
		surface: surfaceOf(l), harness: wakeHarness(l),
	}, true
}

func (e *Engine) deliverAppRestart(ctx context.Context, epoch string, plans []wakePlan, interval time.Duration) {
	// Start owner discovery for every candidate together, so a cold candidate
	// cannot delay an already owned thread's native input. Cold opens retain
	// their existing ordering and pacing after these independent attempts.
	native := make([]chan bool, len(plans))
	for i, plan := range plans {
		native[i] = make(chan bool, 1)
		go func() { _, handled := e.tryNativeRestart(ctx, epoch, plan); native[i] <- handled }()
	}
	for i, plan := range plans {
		select {
		case handled := <-native[i]:
			if handled {
				continue
			}
		case <-ctx.Done():
			return
		}
		// Transitional queue/open pacing; removed with direct app delivery (71154).
		if i > 0 {
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		current, known := currentAppRestartEpoch()
		if !known || current != epoch {
			return // a later app incarnation owns any further sweep
		}
		if ok := e.sendRestartQueue(ctx, epoch, plan); ok {
			e.noteQueuedWake(plan.agent, time.Now())
		}
	}
}

func (e *Engine) sendRestartQueue(ctx context.Context, epoch string, plan wakePlan) bool {
	if plan.nativeOutcome == nil || (plan.nativeOutcome.Disposition != "unloaded" &&
		plan.nativeOutcome.Disposition != "native_failed") {
		if ok, handled := e.tryNativeRestart(ctx, epoch, plan); handled {
			return ok
		}
	}
	if plan.nativeOutcome != nil {
		text, err := e.nativeRestartNotice(ctx, epoch, plan)
		if err != nil || text == "" {
			return false // no stale recipient or restart input on the cold route either
		}
	}
	out := restartQueue(plan.argv, plan.agent, plan.cwd)
	if out.Retryable {
		// The lock was never acquired, so no command ran. One retry is safe;
		// nonzero command exits are ambiguous and are never retried blindly.
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		current, known := currentAppRestartEpoch()
		if !known || current != epoch {
			return false
		}
		out = restartQueue(plan.argv, plan.agent, plan.cwd)
	}
	return e.finishRestartQueue(plan, out)
}

func (e *Engine) finishRestartQueue(plan wakePlan, out wakeexec.RestartQueueOutcome) bool {
	if out.Retryable {
		slog.Warn("app-restart queue admission remained contended after one retry", "agent", plan.agent)
		return false
	}
	if out.Deferred {
		return false // afterAppReturn reconsidering original mail is still due
	}
	e.noteCommandOutcome(plan.agent, plan.argv, out.OK)
	if out.Observation.Recovery {
		plan.queueOutcome = &out.Observation
		e.noteQueueObservation(plan, plan.agent, out.Observation)
		if !plan.queueThreadGone() {
			e.contactAfterQueuedOpen(plan, plan.agent, false)
		}
		return out.OK
	}
	if !out.OK {
		slog.Warn("app-restart queue command did not confirm admission; not retrying ambiguous outcome",
			"agent", plan.agent)
		return false
	}
	e.showInApp(plan, plan.agent)
	return true
}

// Called only on the writer loop, from the two token-authenticated read doors.
func (e *Engine) readAppRestart(token string, now time.Time) (string, error) {
	res, err := e.applyAndLedger(&core.Op{Kind: core.OpReadAppRestart, Token: token}, now)
	if err != nil {
		return "", err
	}
	text, _ := res["notice"].(string)
	return text, nil
}
