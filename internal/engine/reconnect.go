// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/wakeexec"
)

const maxAppReconnects = 128

const reconnectObservationRemedy = "After two failed inventories, recovery waits for the next local Dibs call " +
	"from any agent, which retries these observations together. " +
	"Read outstanding mail on the board if recovery is urgent; no model request from the idle bridge is required."

// SetReconnectPending publishes a derived diagnostic, not coordination state.
// Its count clears on successful observation and is lost safely on restart.
func (e *Engine) SetReconnectPending(n int) { e.reconnectPending.Store(int64(n)) }

func (e *Engine) decorateReconnectPending(b core.Result) {
	if n := e.reconnectPending.Load(); n > 0 {
		b["reconnect_pending"] = int(n)
		b["reconnect_advice"] = fmt.Sprintf(
			"App reconnect recovery is pending for %d bridge observations. %s", n, reconnectObservationRemedy)
	}
}

type reconnectTarget struct {
	agent      string
	created    uint64
	thread     string
	resetQueue bool
}

// AppReconnected observes the running harness; it does not create a session,
// refresh activity, consume mail, or change replayable state. Startup discovery
// can therefore repair delivery before the model has made its first call.
func (e *Engine) AppReconnected(
	ctx context.Context, host string, app harnessenv.AppIncarnation, current ...func() bool,
) (err error) {
	if host == "" || host != e.HostID() || app.PID <= 1 || app.Start == "" {
		return nil
	}
	key := appReconnectKey(host, app)
	at := time.Now()
	defer func() {
		if err != nil {
			e.clearFailedAppReconnect(ctx, key, at)
		}
	}()
	res, err := e.query(ctx, func() core.Result {
		if !bridgeObservationCurrent(current) || !e.appReconnects[key].IsZero() {
			return nil
		}
		e.rememberAppReconnect(key, at)
		e.latestAppReconnectAt = at
		return core.Result{"targets": e.appReconnectTargets(key, at)}
	})
	if err != nil || res == nil {
		return err
	}
	targets, _ := res["targets"].([]reconnectTarget)
	for _, target := range targets {
		if err = e.applyAppReconnectTarget(ctx, key, target, current); err != nil {
			return err
		}
	}
	_, err = e.query(ctx, func() core.Result {
		e.finishAppReconnect(key, at, current)
		return nil
	})
	return err
}

// Only the newest completed observation can replace the saved incarnation.
func (e *Engine) finishAppReconnect(key string, at time.Time, current []func() bool) {
	if !e.appReconnects[key].Equal(at) {
		return
	}
	if !bridgeObservationCurrent(current) {
		delete(e.appReconnects, key)
		return
	}
	if e.latestAppReconnectAt.Equal(at) && e.restartWakes.chatGPTEpoch != key {
		e.restartWakes.chatGPTEpoch = key
		e.saveRestartWakes()
	}
}

func (e *Engine) applyAppReconnectTarget(
	ctx context.Context, key string, target reconnectTarget, current []func() bool,
) error {
	if !bridgeObservationCurrent(current) {
		return nil
	}
	// A process incarnation, rather than clock ordering, invalidates the
	// inferred receipt. Disk I/O stays outside the writer.
	if target.resetQueue {
		if err := wakeexec.NoteQueueReconnect(target.thread, key); err != nil {
			return err
		}
	}
	_, err := e.query(ctx, func() core.Result {
		if !bridgeObservationCurrent(current) {
			return nil
		}
		agent := e.state.Agents[target.agent]
		if agent.Retired() || agent.CreatedSerial != target.created || threadIDOf(agent) != target.thread {
			delete(e.reconnectMail, target.agent)
			return nil
		}
		e.noteArrivalDuringWake(target.agent)
		e.retryWakeDecision(target.agent)
		return nil
	})
	return err
}

func (e *Engine) clearFailedAppReconnect(ctx context.Context, key string, at time.Time) {
	// Failed receipts must clear their own reservation even when the writer
	// is busy for more than a second. A separate short timeout silently turns
	// the next retry into coalesced success; only shutdown may abandon cleanup.
	retry, cancel := context.WithCancel(context.WithoutCancel(ctx))
	defer cancel()
	go func() {
		select {
		case <-e.Done():
			cancel()
		case <-retry.Done():
		}
	}()
	_, _ = e.query(retry, func() core.Result {
		if e.appReconnects[key].Equal(at) {
			delete(e.appReconnects, key)
		}
		return nil
	})
}

// Runs on the writer; all process probes and receipt I/O are outside it.
func (e *Engine) appReconnectTargets(key string, at time.Time) []reconnectTarget {
	previous := e.restartWakes.chatGPTEpoch
	var targets []reconnectTarget
	for id, agent := range e.state.Agents {
		if agent.Retired() || surfaceOf(agent) != harnessenv.ChatGPTApp ||
			e.remoteHostOf(agent) != "" || !e.hasReconnectMail(id) {
			continue
		}
		if previous == key && !e.restartWakeOwed(agent, at) {
			continue
		}
		if previous == "" && len(e.freshCommandKeys(id, at)) == 0 {
			// The first observation may follow a successful startup delivery.
			continue
		}
		thread := threadIDOf(agent)
		if thread == "" {
			continue
		}
		if e.reconnectMail == nil {
			e.reconnectMail = map[string]uint64{}
		}
		e.reconnectMail[id] = agent.CreatedSerial
		if previous != "" && previous != key {
			e.resetCommandIncarnation(id, key)
		}
		if previous != key {
			e.wakers.mu.Lock()
			delete(e.wakers.queued, id)
			delete(e.wakers.queuedPrompt, id)
			delete(e.wakers.queuedMail, id)
			e.wakers.mu.Unlock()
		}
		targets = append(targets, reconnectTarget{
			agent: id, created: agent.CreatedSerial, thread: thread, resetQueue: previous != key,
		})
	}
	sort.Slice(targets, func(i, j int) bool { return targets[i].agent < targets[j].agent })
	return targets
}

func appReconnectKey(host string, app harnessenv.AppIncarnation) string {
	return fmt.Sprintf("%s\x00%d@%s", host, app.PID, app.Start)
}

func (e *Engine) rememberAppReconnect(key string, at time.Time) {
	if e.appReconnects == nil {
		e.appReconnects = map[string]time.Time{}
	}
	if len(e.appReconnects) >= maxAppReconnects {
		var oldest string
		for k, when := range e.appReconnects {
			if oldest == "" || when.Before(e.appReconnects[oldest]) {
				oldest = k
			}
		}
		delete(e.appReconnects, oldest)
	}
	e.appReconnects[key] = at
}

// Reconnect shares actionable classification with socket wakes. Informational
// updates remain available at the next hook; an app restart is not a reason to
// spend a turn on them.
func (e *Engine) hasReconnectMail(agent string) bool {
	return e.actionableSocketMail(e.state.Agents[agent], time.Now(), false)
}

func (e *Engine) hasRetryMail(agent string) bool {
	if e.actionableSocketMail(e.state.Agents[agent], time.Now(), true) {
		return true
	}
	row := e.state.Agents[agent]
	created, reconnecting := e.reconnectMail[agent]
	if !row.Retired() && reconnecting && created == row.CreatedSerial && e.hasReconnectMail(agent) {
		return true
	}
	delete(e.reconnectMail, agent)
	return false
}
