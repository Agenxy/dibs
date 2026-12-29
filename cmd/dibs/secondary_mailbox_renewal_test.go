// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// The completed call in an adoption flow renews this same native stream.
// Reproduce its critical ordering through real stdio/private confirmation:
// new confirmation succeeds, old subscription closes, new subscription opens.
func TestSecondaryMailboxOldCloseCannotEraseNewNativeConfirmation(t *testing.T) {
	f, _, second, sender, lines := secondaryMailboxFixture(t, true)
	waitRecoverySelfWake(t, f, second.id)
	oldFrame, oldGate := make(chan struct{}), make(chan struct{})
	releaseOld := sync.OnceFunc(func() { close(oldGate) })
	t.Cleanup(releaseOld)
	holdOld := func() { close(oldFrame); <-oldGate }
	f.afterInboxFrame.Store(&holdOld)
	secondaryMailboxSend(t, f, sender, second.id, "old-stream-before-native-renewal")
	select {
	case <-oldFrame:
	case <-time.After(3 * time.Second):
		t.Fatal("setup: actual old stream did not reach its flushed frame")
	}
	expectOneRecoveryWake(t, lines, "old-stream-before-native-renewal")
	confirmedThenClosed := make(chan struct{})
	afterConfirm := func(reply *httptest.ResponseRecorder) {
		defer close(confirmedThenClosed)
		var envelope struct {
			Result struct {
				OK bool `json:"ok"`
			} `json:"result"`
		}
		if json.Unmarshal(reply.Body.Bytes(), &envelope) != nil || !envelope.Result.OK {
			t.Error("setup: actual private native confirmation was not accepted")
		}
		releaseOld()
		deadline := time.After(3 * time.Second)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			if live, _ := f.eng.SelfWaking(second.id); !live {
				return
			}
			select {
			case <-tick.C:
			case <-deadline:
				t.Error("setup: old claim did not close before the new confirmation reply")
				return
			}
		}
	}
	f.afterNativeConfirm.Store(&afterConfirm)
	custodyFixtureCall(t, f, "update", map[string]any{
		"token": second.token, "description": "completed native call renews this mailbox",
	})
	select {
	case <-confirmedThenClosed:
	case <-time.After(4 * time.Second):
		t.Fatal("setup: native renewal did not reach the real confirmation")
	}
	deadline := time.After(3 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if live, _ := f.eng.SelfWaking(second.id); live {
			break
		}
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal("the old stream closing erased the already accepted native renewal confirmation")
		}
	}
	secondaryMailboxSend(t, f, sender, second.id, "new-stream-after-native-renewal")
	expectOneRecoveryWake(t, lines, "new-stream-after-native-renewal")
}
