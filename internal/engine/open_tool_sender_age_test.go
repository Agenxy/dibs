// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/testcodexipc"
)

func TestOpenToolSenderInboxReportsLongCallAge(t *testing.T) {
	for _, tc := range []struct {
		age      time.Duration
		messages int
	}{{29 * time.Minute, 1}, {31 * time.Minute, 1}, {29 * time.Minute, 2}, {31 * time.Minute, 2}} {
		t.Run(fmt.Sprintf("%s/%d", tc.age, tc.messages), func(t *testing.T) {
			age := tc.age
			now := time.Now().UTC()
			started, called := now.Add(-23*time.Hour), now.Add(-age)
			prior := wakeAppLifetimeProbe.Load()
			wakeAppLifetimeProbe.Store(func() harnessenv.WakeAppLifetime {
				return harnessenv.WakeAppLifetime{Known: true, StartedAt: started.Add(-time.Hour), ObservedAt: time.Now()}
			})
			t.Cleanup(func() { wakeAppLifetimeProbe.Store(prior) })
			f := newAcceptedContactFixture(t)
			id, _ := f.send(t, core.MsgRequest, 1)
			for n := 2; n <= tc.messages; n++ {
				f.send(t, core.MsgRequest, n)
			}
			writeOpenToolContactRollout(t, started, called, "running")
			turn := harnessenv.ReadWakeTurn(testcodexipc.Thread, time.Now())
			if !turn.OpenToolCallAt.Equal(called) {
				t.Fatalf("setup: unanswered call missing: %+v", turn)
			}
			waitOpenToolRollout(t, f, turn)
			_, err := f.e.query(f.ctx, func() core.Result {
				f.e.acceptedContacts["worker"].items[id] = now.Add(-acceptedContactTestBound - time.Minute)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := f.sweep(t, time.Now(), id); got["contacts"] != 0 || got["pending"] != true {
				t.Fatalf("call age changed owner alert or pending mail: %v", got)
			}
			view, err := f.e.Inbox(f.ctx, f.sender)
			text := fmt.Sprint(view["agent_updates"])
			if err != nil || !strings.Contains(text, "queued behind a running turn since "+wakeTime(started)) {
				t.Fatalf("sender Inbox lost queued receipt: %s / %v", text, err)
			}
			want := "its current tool call has been open since " + wakeTime(called) + " and may be waiting for approval"
			if strings.Contains(text, want) != (age >= 30*time.Minute) ||
				strings.Contains(text, "may be waiting for approval") != (age >= 30*time.Minute) {
				t.Fatalf("sender Inbox has wrong 30-minute call-age note: age=%s want=%q got=%s", age, want, text)
			}
			if strings.Count(text, "queued behind a running turn") != 1 ||
				(tc.messages == 2 && !strings.Contains(text, "2 messages to worker")) {
				t.Fatalf("call-age advice broke coalesced sender receipt: %s", text)
			}
			if strings.Contains(text, "PRIVATE-") {
				t.Fatal("tool contents escaped into sender Inbox")
			}
		})
	}
}
