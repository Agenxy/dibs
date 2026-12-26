// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package harnessenv

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procinfo"
)

func TestWakeAppLifetimeRequiresTheSurvivingMain(t *testing.T) {
	prior := appProcessPass
	t.Cleanup(func() { appProcessPass = prior })
	now := time.Now().UTC()
	call := now.Add(-6 * time.Hour)
	turn := WakeTurn{TurnActivity: TurnActivity{State: TurnInProgress, ObservedAt: call}, StartedAt: call.Add(-time.Hour), OpenToolCallAt: call}
	main := func(pid int, start time.Time) string {
		return fmt.Sprintf("%d %s /Applications/ChatGPT.app/Contents/MacOS/ChatGPT\n", pid, procinfo.Stamp(start))
	}
	for _, tc := range []struct {
		name, rows  string
		known, busy bool
	}{
		{"same-main", main(123, call.Add(-time.Hour)), true, true},
		{"restarted", main(124, call.Add(time.Hour)), true, false},
		{"quit", "", true, false},
		{"helper-remnant", "123 Mon Oct 5 13:00:00 2026 /Applications/ChatGPT.app/Contents/Resources/codex\n", true, false},
		{"invalid-start", "123 Mon Oct 5 xx:xx:xx 2026 /Applications/ChatGPT.app/Contents/MacOS/ChatGPT\n", false, false},
		{"ambiguous-main", main(123, call.Add(-time.Hour)) + main(124, call.Add(-time.Hour)), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			appProcessPass = func(ctx context.Context) (*processPass, error) { return fixtureProcessPass(ctx, tc.rows, false), nil }
			app := ObserveWakeAppLifetime()
			at := time.Now()
			if app.Known != tc.known || turn.ActiveSince(at, at.Add(-2*time.Minute), app) != tc.busy {
				t.Fatalf("main-process evidence misclassified: %+v known=%t busy=%t", app, tc.known, tc.busy)
			}
		})
	}
	appProcessPass = func(context.Context) (*processPass, error) { return nil, errors.New("fixture: inventory denied") }
	if app := ObserveWakeAppLifetime(); app.Known || turn.ActiveSince(time.Now(), now.Add(-2*time.Minute), app) {
		t.Fatalf("unreadable inventory extended a silent turn: %+v", app)
	}
}

func TestWakeAppLifetimeRejectsReusedPIDAndUnreadableIncarnation(t *testing.T) {
	priorPass, priorPath, priorSame := appProcessPass, nativeProcessPath, nativeProcessSame
	t.Cleanup(func() { appProcessPass, nativeProcessPath, nativeProcessSame = priorPass, priorPath, priorSame })
	for _, unreadable := range []bool{false, true} {
		t.Run(fmt.Sprint(unreadable), func(t *testing.T) {
			appProcessPass = func(ctx context.Context) (*processPass, error) {
				return &processPass{ctx: ctx, native: true, rows: map[int]processIdentity{
					123: {comm: "ChatGPT", kernel: procinfo.Process{PID: 123, Start: time.Now().Add(-time.Hour)}},
				}}, nil
			}
			nativeProcessPath = func(int) (string, error) { return chatGPTRoot + "Contents/MacOS/ChatGPT", nil }
			nativeProcessSame = func(procinfo.Process) (bool, error) {
				if unreadable {
					return false, errors.New("fixture: incarnation denied")
				}
				return false, nil
			}
			if app := ObserveWakeAppLifetime(); !app.StartedAt.IsZero() || app.Known == unreadable {
				t.Fatalf("PID reuse/unknown incarnation acquired lifetime proof: %+v", app)
			}
		})
	}
}

func TestWakeActiveSincePreservesRecencyFallback(t *testing.T) {
	now := time.Now()
	turn := WakeTurn{TurnActivity: TurnActivity{State: TurnInProgress, ObservedAt: now.Add(-time.Second)}, StartedAt: now.Add(-time.Hour)}
	if !turn.ActiveSince(now, now.Add(-2*time.Minute), WakeAppLifetime{}) {
		t.Fatal("missing process evidence removed the existing fresh-turn grace")
	}
	turn.ObservedAt = now.Add(-time.Hour)
	turn.OpenToolCallAt = now.Add(-30 * time.Minute)
	app := WakeAppLifetime{Known: true, StartedAt: now.Add(-2 * time.Hour), ObservedAt: now}
	if !turn.ActiveSince(now, now.Add(-2*time.Minute), app) {
		t.Fatal("surviving main did not extend open-call activity")
	}
	for _, mutate := range []func(*WakeTurn, *WakeAppLifetime){
		func(w *WakeTurn, _ *WakeAppLifetime) { w.OpenToolCallAt = time.Time{} },
		func(w *WakeTurn, _ *WakeAppLifetime) { w.OpenToolCallAt = now.Add(time.Minute) },
		func(w *WakeTurn, _ *WakeAppLifetime) { w.State = TurnBetween },
		func(_ *WakeTurn, a *WakeAppLifetime) { a.Known = false },
		func(_ *WakeTurn, a *WakeAppLifetime) { a.StartedAt = time.Time{} },
		func(_ *WakeTurn, a *WakeAppLifetime) { a.StartedAt = now },
		func(_ *WakeTurn, a *WakeAppLifetime) { a.ObservedAt = now.Add(-3 * time.Minute) },
		func(_ *WakeTurn, a *WakeAppLifetime) { a.ObservedAt = now.Add(time.Minute) },
	} {
		copyTurn, copyApp := turn, app
		mutate(&copyTurn, &copyApp)
		if copyTurn.ActiveSince(now, now.Add(-2*time.Minute), copyApp) {
			t.Fatalf("missing/terminal/future/stale evidence extended activity: %+v %+v", copyTurn, copyApp)
		}
	}
}
