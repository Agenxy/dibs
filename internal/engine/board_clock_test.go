// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
)

func TestBoardClockDoesNotAppendBeforeLastRecordedOperation(t *testing.T) {
	e, path, last, _ := clockReplayFixture(t)
	e.SetClockTrust(func() bool { return true })
	e.boot(last.Add(-42 * time.Minute))
	_, err := e.applyAndLedger(&core.Op{
		Kind: core.OpSendMessage, Token: "clock-sender-token", To: "recipient",
		MsgType: core.MsgQuestion, Body: "sent before the wall clock caught up",
	}, last.Add(-41*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var line ledger.Line
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		if line.S > 3 && line.T.Before(last) {
			t.Fatalf("operation %d was appended at %s, before durable time %s", line.S, line.T, last)
		}
	}
}

func TestBoardClockDefersExpiryWhileBootClockIsUntrusted(t *testing.T) {
	e, _, last, serial := clockReplayFixture(t)
	e.SetClockTrust(func() bool { return false })
	e.boot(last.Add(-42 * time.Minute))
	e.sweep(last.Add(8 * 24 * time.Hour))
	got := e.state.Messages[serial]
	if got == nil || got.State != core.MsgStatePending {
		t.Fatalf("the forward jump expired or removed a pending question: %+v", got)
	}
	if e.state.Agents["recipient"].Status != core.StatusActive {
		t.Fatal("the forward jump advanced the recipient's lifecycle")
	}
}

func TestBoardClockTrustGainSwitchesTimestampButPreservesResponseWindow(t *testing.T) {
	e, path, last, serial := clockReplayFixture(t)
	trusted := false
	e.SetClockTrust(func() bool { return trusted })
	e.boot(last.Add(-42 * time.Minute))
	trusted = true
	corrected := last.Add(42 * time.Minute)
	e.sweep(corrected)
	if e.state.Messages[serial].State != core.MsgStatePending {
		t.Fatal("switching to trusted UTC expired a question before its window elapsed")
	}
	if _, err := e.applyAndLedger(&core.Op{
		Kind: core.OpSendMessage, Token: "clock-sender-token", To: "recipient",
		MsgType: core.MsgQuestion, Body: "sent after synchronization",
	}, corrected); err != nil {
		t.Fatal(err)
	}
	if sent := e.state.Messages[e.state.Serial].SentAt; sent.Before(corrected) {
		t.Fatalf("UTC synchronization did not date new operations: %s", sent)
	}
	e.sweep(corrected.Add(11 * time.Minute))
	if e.state.Messages[serial].State == core.MsgStatePending {
		t.Fatal("the protected response window never elapsed")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"required_features":["sweep-expiry-cutoff/v1"]`) ||
		!strings.Contains(string(data), `"expiry_cutoff":`) {
		t.Fatal("the cutoff or its rollback reader fence was not recorded")
	}
	box, err := ledger.LoadOrCreateKey(filepath.Join(filepath.Dir(path), "key"))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := ledger.OpenReadOnly(path, e.state.NodeID, box)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	replayed := core.NewState(e.state.NodeID, e.state.Limits)
	if _, err := reader.Replay(replayed); err != nil {
		t.Fatal(err)
	}
	if replayed.Serial != e.state.Serial || !reflect.DeepEqual(replayed.Messages, e.state.Messages) {
		t.Fatal("clock correction did not replay to the same mailbox state")
	}
}

func TestBoardClockWithoutSyncExpiresOnlyAfterObservedUptime(t *testing.T) {
	e, _, last, serial := clockReplayFixture(t)
	e.SetClockTrust(func() bool { return false })
	var up time.Duration
	e.clock.readUptime = func() (time.Duration, bool) { return up, true }
	e.boot(last.Add(-42 * time.Minute))
	e.sweep(last.AddDate(0, 0, 7))
	if msg := e.state.Messages[serial]; msg == nil || msg.State != core.MsgStatePending {
		t.Fatal("an untrusted wall jump advanced mail expiry")
	}
	up = 12 * time.Minute
	e.sweep(last.AddDate(0, 0, 7))
	if msg := e.state.Messages[serial]; msg != nil && msg.State == core.MsgStatePending {
		t.Fatal("the question did not expire after twelve minutes of observed uptime, including suspend")
	}
}

func TestBoardClockKeepsTrustWhenKernelFlagDrops(t *testing.T) {
	e, _, last, serial := clockReplayFixture(t)
	trusted := true
	e.SetClockTrust(func() bool { return trusted })
	var up time.Duration
	e.clock.readUptime = func() (time.Duration, bool) { return up, true }
	e.boot(last)
	trusted = false
	offline := last.Add(10 * time.Hour)
	up = 10 * time.Hour
	e.sweep(offline)
	if msg := e.state.Messages[serial]; msg != nil && msg.State == core.MsgStatePending {
		t.Fatal("loss of the kernel flag stopped already trusted expiry")
	}
}

func TestBoardClockPreservesWindowsWhenSynchronizationReturnsWithAJump(t *testing.T) {
	e, _, last, serial := clockReplayFixture(t)
	trusted := true
	e.SetClockTrust(func() bool { return trusted })
	var up time.Duration
	e.clock.readUptime = func() (time.Duration, bool) { return up, true }
	e.boot(last)
	trusted = false
	up = time.Minute
	e.sweep(last.Add(up))
	trusted = true
	up += time.Minute
	e.sweep(last.AddDate(0, 0, 7))
	if msg := e.state.Messages[serial]; msg == nil || msg.State != core.MsgStatePending {
		t.Fatal("restoring kernel synchronization spent the response window on a wall jump")
	}
}

func TestBoardClockUntrustedFutureBootDoesNotAdvanceDurableTime(t *testing.T) {
	e, _, last, serial := clockReplayFixture(t)
	trusted := false
	e.SetClockTrust(func() bool { return trusted })
	future := last.AddDate(12, 0, 0)
	e.boot(future)
	_, err := e.applyAndLedger(&core.Op{
		Kind: core.OpSendMessage, Token: "clock-sender-token", To: "recipient",
		MsgType: core.MsgNotify, Body: "sent while the wall clock was too far ahead",
	}, future)
	if err != nil {
		t.Fatal(err)
	}
	got := e.state.Messages[e.state.Serial].SentAt
	if got.Before(last) || got.After(last.Add(time.Minute)) {
		t.Errorf("untrusted boot changed the durable epoch: latest %s, prior %s", got, last)
	}
	trusted = true
	e.sweep(last.Add(time.Minute))
	if !e.clock.useUTC {
		t.Error("expiry stayed paused after synchronization corrected the future wall clock")
	}
	e.sweep(last.Add(12 * time.Minute))
	if message := e.state.Messages[serial]; message != nil && message.State == core.MsgStatePending {
		t.Error("the original question never expired after its response window elapsed")
	}
}

func TestBoardClockLeavesPlatformsWithoutClockTrustUnchanged(t *testing.T) {
	e, path, last, serial := clockReplayFixture(t)
	e.boot(last.Add(-42 * time.Minute))
	e.sweep(last.Add(42 * time.Minute))
	if e.state.Messages[serial] != nil && e.state.Messages[serial].State == core.MsgStatePending {
		t.Error("a platform without clock trust delayed its normal expiry")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "sweep-expiry-cutoff/v1") {
		t.Error("a platform without clock trust wrote the Linux cutoff feature")
	}
}

func TestBoardClockForwardCorrectionUsesWallDuration(t *testing.T) {
	e := &Engine{}
	trusted := false
	e.SetClockTrust(func() bool { return trusted })
	boot := time.Now()
	e.startBoardClock(boot)
	trusted = true
	corrected := steppedClockSample(t, boot, 8*24*time.Hour, time.Second)
	e.clock.sample(corrected, e.clock.trusted())
	cutoff := e.clock.expiryAt(e.clock.at(corrected))
	if cutoff.UTC().After(boot.UTC().Add(time.Minute)) {
		t.Fatalf("monotonic representation hid an eight-day wall correction: cutoff %s, boot %s", cutoff, boot)
	}
}

func TestBoardClockBackwardCorrectionKeepsLedgerFloorAndCredentialAge(t *testing.T) {
	e := &Engine{}
	e.SetClockTrust(func() bool { return true })
	boot := time.Now()
	e.startBoardClock(boot)
	e.clock.noteAppend(e.clock.at(boot))
	before, known := e.AccessTime()
	if !known {
		t.Fatal("trusted clock did not establish credential age")
	}
	corrected := steppedClockSample(t, boot, -42*time.Minute, time.Minute)
	e.clock.sample(corrected, e.clock.trusted())
	if e.clock.useUTC {
		t.Error("a monotonic advance hid a backward wall step below the ledger floor")
	}
	if got := e.clock.at(corrected); got.UTC().Before(boot.UTC()) {
		t.Errorf("the next operation would regress the ledger date: %s before %s", got, boot)
	}
	after, known := e.AccessTime()
	if !known || after.UTC().Before(before.UTC()) {
		t.Errorf("a backward wall step extended credential lifetime: %s -> %s", before, after)
	}
}

// time.Time has no public constructor for independent wall and monotonic
// readings. Replace only its monotonic field in this fixture, and verify both
// observed clocks before using the sample in a policy test.
func steppedClockSample(t *testing.T, start time.Time, wall, elapsed time.Duration) time.Time {
	t.Helper()
	type timeFields struct {
		wall uint64
		mono int64
		loc  *time.Location
	}
	sample, monotonic := start.Add(wall), start.Add(elapsed)
	if unsafe.Sizeof(sample) != unsafe.Sizeof(timeFields{}) {
		t.Fatal("time.Time layout changed; update the wall-step fixture")
	}
	(*timeFields)(unsafe.Pointer(&sample)).mono = (*timeFields)(unsafe.Pointer(&monotonic)).mono // #nosec G103 -- test fixture
	if sample.Sub(start) != elapsed || sample.UTC().Sub(start.UTC()) != wall {
		t.Fatal("fixture did not produce independent wall and monotonic readings")
	}
	return sample
}

func clockReplayFixture(t *testing.T) (*Engine, string, time.Time, uint64) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "ledger.jsonl")
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	open := func() *ledger.Ledger {
		t.Helper()
		led, err := ledger.Open(path, "clock-fixture", box)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = led.Close() })
		return led
	}
	led := open()
	limits := core.DefaultLimits()
	last := time.Date(2026, 12, 30, 18, 50, 42, 0, time.UTC)
	st := core.NewState("clock-fixture", limits)
	for _, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "sender", NewToken: "clock-sender-token"},
		{Kind: core.OpRegister, Name: "recipient", NewToken: "clock-recipient-token"},
		{Kind: core.OpSendMessage, AgentID: "sender", To: "recipient", MsgType: core.MsgQuestion, Body: "pending clock fixture"},
	} {
		if _, _, err := st.Apply(op, last); err != nil {
			t.Fatal(err)
		}
		if err := led.Append(st.Serial, last, op); err != nil {
			t.Fatal(err)
		}
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := open()
	replayed := core.NewState("clock-fixture", limits)
	if n, err := reopened.Replay(replayed); n != 3 || err != nil {
		t.Fatalf("setup: replayed %d records, error %v", n, err)
	}
	return New(replayed, reopened, nil), path, last, st.Serial
}
