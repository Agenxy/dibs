// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A failed write's pending notice survives replacement of the bridge image.
func TestAFailedNoticeSurvivesAnInPlaceUpgrade(t *testing.T) {
	// This is the pre-refresh upgrade fixture. A preceding real-daemon
	// fixture can leave refresh-capable streams in the process-wide handoff;
	// carrying those would require a fresh read from the deliberately absent
	// daemon below, not exercise restoration of the compatibility notice.
	resetWakeStreams()
	t.Cleanup(resetWakeStreams)
	sock := sockPath(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	fixtureSelfWakeIdentity(t, sock)
	t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "child-token")
	t.Cleanup(func() { recordWakePending(false, "") })
	lines := listenLines(t, sock)
	// The old image: one delivered notice, then an ambiguous failed write.
	old := &selfWaker{socket: sock, token: "child-token", cooldown: time.Hour}
	if err := old.wake(testWakeNotice); err != nil {
		t.Fatal("setup:", err)
	}
	if got := collect(lines, 2, 2*time.Second); len(got) != 2 {
		t.Fatalf("setup: %d line(s) from the first notice, want 2", len(got))
	}
	old.deliverFn = func(string) error { return syscall.ETIMEDOUT }
	if err := old.wake(testWakeNotice); err == nil {
		t.Fatal("setup: the ambiguous failed write reported success")
	}
	t.Cleanup(func() { old.mu.Lock(); old.timer.Stop(); old.mu.Unlock() })
	if !handoffState().WakePending {
		t.Fatal("the handoff does not say a notice is owed")
	}
	env, err := carryEnv(handoffState())
	if err != nil {
		t.Fatal(err)
	}
	var blob string
	for _, kv := range env {
		if len(kv) > len(bridgeStateEnv)+1 && kv[:len(bridgeStateEnv)+1] == bridgeStateEnv+"=" {
			blob = kv[len(bridgeStateEnv)+1:]
		}
	}
	var carried bridgeState
	if err := json.Unmarshal([]byte(blob), &carried); err != nil || !carried.WakePending {
		t.Fatalf("the owed notice is not in the handoff: %+v %v", carried, err)
	}
	if len(carried.WakeStreams) != 0 || carried.WakeToken != "" {
		t.Fatal("setup: the pre-refresh handoff includes an unrelated subscription")
	}
	// The new image.
	t.Setenv(bridgeStateEnv, blob)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var iw inboxWatcher
	var streams sync.WaitGroup
	out := &syncWriter{w: bufio.NewWriter(io.Discard)}
	restoreCarried(ctx, &http.Client{}, "http://127.0.0.1:1/mcp", "secret", out, &streams, &iw, true, shipTiming{})
	if got := collect(lines, 2, 2*time.Second); len(got) != 2 {
		t.Fatalf("after the upgrade %d line(s) arrived, want 2: the notice the old image owed is "+
			"gone with its timer, and the cursor has passed the event", len(got))
	}
}

// A delivery that failed arms a retry, and the handoff says so for as long
// as that retry is armed: an upgrade in that window must deliver the notice.
func TestAFailedDeliverysRetryIsOwedInTheHandoff(t *testing.T) {
	t.Cleanup(func() { recordWakePending(false, "") })
	sock := sockPath(t)
	w := &selfWaker{socket: sock, token: "tok", cooldown: time.Hour}
	w.deliverFn = func(string) error { return syscall.ETIMEDOUT }
	if err := w.wake(testWakeNotice); err == nil {
		t.Fatal("setup: an ambiguous failed write reported success")
	}
	t.Cleanup(func() { w.mu.Lock(); w.timer.Stop(); w.mu.Unlock() })
	if !wakeIsPending() {
		t.Fatal("a failed delivery armed a retry and the handoff says nothing is owed: an " +
			"upgrade before the retry fires loses the notice with the timer")
	}
}

// A notice delivered once is not queued again when the daemon replays the
// same serial on a resumed subscription.
func TestADuplicateNotificationDoesNotQueueASecondWake(t *testing.T) {
	sock := sockPath(t)
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	fixtureSelfWakeIdentity(t, sock)
	t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "child-token")
	t.Cleanup(func() { recordWakePending(false, "") })
	lines := listenLines(t, sock)
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		q := `data: {"jsonrpc":"2.0","method":"notifications/resources/updated","params":{"uri":"dibs://inbox","_meta":{"com.dibs/event":"message.sent","com.dibs/msg_type":"question","com.dibs/serial":7,"com.dibs/digest":"mail for your agent."}}}` + "\n\n"
		_, _ = fmt.Fprint(w, q, q)
		// THE SAME SERIAL AGAIN, which is what a duplicate is.
		//
		// This sent serial 8 as a notify, and relied on a notify waking
		// nobody: a different message that happened to be inert, not a
		// duplicate at all. Mail wakes an agent now, so that fixture asserted
		// something the test never meant. Replaying 7 is the case
		// `alreadySeen` exists for: the daemon hands a resumed subscription
		// its gap twice, and the second copy must not queue a second wake.
		_, _ = fmt.Fprint(w, q)
		_, _ = fmt.Fprint(w, `data: {"jsonrpc":"2.0","method":"notifications/resources/updated","params":{"uri":"dibs://inbox","_meta":{"com.dibs/event":"message.acked","com.dibs/msg_type":"question","com.dibs/serial":8}}}`+"\n\n")
		fl.Flush()
		<-hold // the fake daemon holds its stream open until the test is done
	}))
	defer srv.Close()
	defer close(hold)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var iw inboxWatcher
	iw.start(ctx, srv.Client(), srv.URL, "local-secret", "agent-token")
	if got := collect(lines, 2, 2*time.Second); len(got) != 2 {
		t.Fatalf("setup: %d line(s) from the first notice, want 2", len(got))
	}
	// The stream is processed in order: once serial 8 is the cursor, the
	// duplicate 7 has been seen and decided.
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	deadline := time.After(3 * time.Second)
	for {
		since := iw.sinceOf("agent-token")
		if since >= 8 {
			break
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("the watcher never reached serial 8")
		}
	}
	if wakeIsPending() {
		t.Fatal("the replayed copy of a notice already delivered queued a second wake at the cooldown")
	}
}
