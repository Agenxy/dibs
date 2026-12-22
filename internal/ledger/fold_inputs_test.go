// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestRecordedFoldInputsNativeRawAndSnapshotTail(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(map[bool]string{false: "empty-queue", true: "pending-transfer"}[pending], func(t *testing.T) {
			recordedFoldInputsNativeHistory(t, pending)
		})
	}
}

func recordedFoldInputsNativeHistory(t *testing.T, pending bool) {
	t.Helper()
	limits := core.DefaultLimits()
	limits.DefaultDeadline, limits.MaxDeadline, limits.MaxDeadlineDormant = 10*time.Minute, time.Hour, 48*time.Hour
	limits.AgentTTL = time.Minute
	led, path := newLedger(t)
	live := core.NewState("test", limits)
	write := func(op *core.Op, at time.Time) {
		t.Helper()
		op.Retention, op.Fold = core.PlanRetentionInputs(op, limits), core.PlanFoldInputs(op, limits)
		if err := live.Admit(op); err != nil {
			t.Fatal("native history admission:", op.Kind, err)
		}
		before := live.Serial
		apply(t, live, led, op, at)
		if live.Serial != before+1 {
			t.Fatal("setup: native history did not actually append:", op.Kind)
		}
	}
	features := []string{core.FeatureBoardLinks, core.FeatureBoardLinkMail, core.FeatureFoldInputs, core.FeatureRetentionInputs}
	slices.Sort(features)
	write(&core.Op{Kind: core.OpRequireV24Features, RequiredFeatures: features}, t0)
	for _, name := range []string{"writer", "reader", "persistent"} {
		op := &core.Op{Kind: core.OpRegister, Name: name, NewToken: name, Nonce: name + "-nonce"}
		if name == "persistent" {
			op.AgentKind = core.KindPersistent
		}
		write(op, t0)
		write(&core.Op{Kind: core.OpAckBoard, Token: name}, t0)
	}
	for _, scenario := range []struct {
		to       string
		seconds  int
		deferred bool
	}{
		{"reader", 0, false},
		{"reader", 1 << 30, false},
		{"persistent", 1 << 30, false},
		{"reader", 0, true},
		{"persistent", 1 << 30, true},
	} {
		write(&core.Op{
			Kind: core.OpSendMessage, Token: "writer", To: scenario.to,
			MsgType: core.MsgQuestion, Body: "native recorded clock", DeadlineSec: scenario.seconds,
			DeliveryStart: scenario.deferred,
		}, t0.Add(time.Second))
	}
	// A short-policy writer really appended a reattachment. Without the TTL
	// input a long-policy reader would treat it as a response-loss no-op and
	// fail the ledger's serial contract, not merely return different wording.
	write(&core.Op{Kind: core.OpRegister, Name: "writer", Nonce: "writer-nonce", NewToken: "writer-returned"}, t0.Add(5*time.Minute))
	write(&core.Op{Kind: core.OpAckBoard, Token: "writer-returned"}, t0.Add(5*time.Minute))
	id, pin := strings.Repeat("7", 32), strings.Repeat("8", 64)
	link := &core.BoardLink{ID: id, Alias: "peer", Remote: "127.0.0.1:4780", PeerPin: pin}
	write(&core.Op{Kind: core.OpLinkPrepare, BoardLink: link}, t0.Add(6*time.Minute))
	write(&core.Op{Kind: core.OpLinkConfirm, BoardLink: link}, t0.Add(6*time.Minute))
	write(&core.Op{
		Kind: core.OpLinkEnqueue, Token: "writer-returned", LinkID: id, To: "remote@peer",
		LinkTransfer: &core.LinkTransfer{To: "remote"}, MsgType: core.MsgQuestion, Body: "native linked clock",
	}, t0.Add(6*time.Minute))
	transfer := live.BoardLinkMail[id].Pending[0]
	receipt := foldInputPeerReceipt(t, id, pin, transfer)
	write(&core.Op{Kind: core.OpLinkReceipt, LinkID: id, LinkedReceipt: &receipt}, t0.Add(7*time.Minute))
	if live.Messages[transfer.Origin].Deadline != t0.Add(7*time.Minute).Add(limits.MaxDeadlineDormant) ||
		len(live.BoardLinkMail[id].Pending) != 0 {
		t.Fatal("setup: receipt did not start its recorded clock and release the queue")
	}
	if pending {
		write(&core.Op{
			Kind: core.OpLinkEnqueue, Token: "writer-returned", LinkID: id, To: "remote@peer",
			LinkTransfer: &core.LinkTransfer{To: "remote"}, MsgType: core.MsgQuestion, Body: "actual pending linked transfer",
		}, t0.Add(8*time.Minute))
	}
	write(&core.Op{Kind: core.OpSetSlot, Token: "writer-returned", Text: "actual recent tail"}, t0.Add(49*time.Hour))
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	var policies []core.Limits
	for _, duration := range []time.Duration{time.Second, time.Minute, 96 * time.Hour} {
		current := limits
		current.DefaultDeadline, current.MaxDeadline, current.MaxDeadlineDormant, current.AgentTTL = duration, duration, duration, duration
		policies = append(policies, current)
		retention901EqualState(t, retention901Replay(t, path, current, false), live, current)
	}
	compacted := retention901Replay(t, path, limits, true)
	if !pending {
		// The compactor returns its raw fold. Reopen the file to measure the
		// actual snapshot decode, rather than claiming the writer read itself.
		proveEmptyLinkQueueObservations(t, live, retention901Replay(t, path, limits, false), id)
	}
	foldInputEqualSnapshotState(t, compacted, live, limits)
	header, exists, err := SnapshotAnchor(path)
	info, statErr := os.Stat(path)
	if err != nil || !exists || header.Serial != live.Serial-1 || statErr != nil || info.Size() == 0 ||
		!slices.Contains(header.Features, core.FeatureFoldInputs) {
		t.Fatal("setup: actual default-window snapshot and nonempty tail missing:", header, err, statErr)
	}
	for _, current := range policies {
		foldInputEqualSnapshotState(t, retention901Replay(t, path, current, false), live, current)
	}
}

// Only Pending's zero-length representation is equivalent here. The proof
// below checks public projections and the next fold, not just len(). All other
// fields still participate in the complete JSON-visible state comparison.
func foldInputEqualSnapshotState(t *testing.T, got, want *core.State, limits core.Limits) {
	t.Helper()
	copyQueues := func(st *core.State) *core.State {
		copy := *st
		if st.BoardLinkMail != nil {
			copy.BoardLinkMail = make(map[string]*core.BoardLinkMail, len(st.BoardLinkMail))
			for id, row := range st.BoardLinkMail {
				clone := *row
				if len(row.Pending) == 0 {
					clone.Pending = nil
				}
				copy.BoardLinkMail[id] = &clone
			}
		}
		return &copy
	}
	retention901EqualState(t, copyQueues(got), copyQueues(want), limits)
}

func proveEmptyLinkQueueObservations(t *testing.T, live, restored *core.State, id string) {
	t.Helper()
	if live.BoardLinkMail[id].Pending == nil || restored.BoardLinkMail[id].Pending != nil {
		t.Fatal("setup: the actual snapshot must exercise empty-to-nil Pending")
	}
	for name, values := range map[string][2]any{
		"board":             {live.Board(), restored.Board()},
		"admin link result": {live.BoardLinkList(t0), restored.BoardLinkList(t0)},
	} {
		a, err := json.Marshal(values[0])
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(values[1])
		if err != nil || !bytes.Equal(a, b) {
			t.Fatalf("empty Pending changed %s JSON: %v\n%s\n%s", name, err, a, b)
		}
	}
	var outcomes []struct {
		Result core.Result
		Events []core.Event
		State  *core.State
	}
	for _, st := range []*core.State{live, restored} {
		// JSON retains the very []/null distinction under test. Both copies
		// discard transport-only tokens identically; use recorded AgentID.
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		var copy core.State
		if err := json.Unmarshal(raw, &copy); err != nil {
			t.Fatal(err)
		}
		op := &core.Op{
			Kind: core.OpLinkEnqueue, AgentID: "writer", LinkID: id, To: "remote@peer",
			LinkTransfer: &core.LinkTransfer{To: "remote"}, MsgType: core.MsgQuestion, Body: "after empty restore",
		}
		result, events, err := copy.Apply(op, t0.Add(50*time.Hour))
		if err != nil || len(copy.BoardLinkMail[id].Pending) != 1 {
			t.Fatal("post-restore fold setup:", err)
		}
		outcomes = append(outcomes, struct {
			Result core.Result
			Events []core.Event
			State  *core.State
		}{result, events, &copy})
	}
	if !reflect.DeepEqual(outcomes[0].Result, outcomes[1].Result) || !reflect.DeepEqual(outcomes[0].Events, outcomes[1].Events) {
		t.Fatal("nil/empty Pending changed the next fold result or events")
	}
	retention901EqualState(t, outcomes[0].State, outcomes[1].State, live.Limits)
}

// The digest comes from an actual admitted receiving fold, not a hand-copy of
// the transfer digest algorithm or a fabricated sender receipt.
func foldInputPeerReceipt(t *testing.T, id, pin string, transfer core.LinkTransfer) core.LinkReceipt {
	t.Helper()
	peer := core.NewState("peer", core.DefaultLimits())
	link := &core.BoardLink{ID: id, Alias: "origin", Remote: "127.0.0.1:4781", PeerPin: pin}
	for _, op := range []*core.Op{
		{Kind: core.OpRegister, Name: "remote", NewToken: "remote"},
		{Kind: core.OpGrantRole, To: "remote", Mode: core.RoleAdmin},
		{Kind: core.OpLinkPrepare, BoardLink: link},
		{Kind: core.OpLinkConfirm, BoardLink: link},
	} {
		if err := peer.Admit(op); err != nil {
			t.Fatal("peer setup admission:", op.Kind, err)
		}
		if _, _, err := peer.Apply(op, t0); err != nil {
			t.Fatal("peer setup fold:", op.Kind, err)
		}
	}
	op := &core.Op{Kind: core.OpLinkReceive, LinkID: id, LinkPeerPin: pin, LinkTransfer: &transfer}
	if err := peer.Admit(op); err != nil {
		t.Fatal("peer receipt admission:", err)
	}
	result, _, err := peer.Apply(op, t0.Add(7*time.Minute))
	if err != nil {
		t.Fatal("peer receipt fold:", err)
	}
	return result["receipt"].(core.LinkReceipt)
}

func TestFoldInputWireVocabularyIsFrozen(t *testing.T) {
	all := map[string]bool{}
	for typ, want := range map[reflect.Type][]string{
		reflect.TypeFor[core.FoldInputs]():     {"linked_deadline_ns", "register_ttl_ns", "send"},
		reflect.TypeFor[core.SendFoldInputs](): {"default_deadline_ns", "max_deadline_ns", "persistent_deadline_ns"},
	} {
		got := declaredTagsOf(typ)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s wire inputs changed: got %v want %v", typ, got, want)
		}
		for _, field := range got {
			all[field] = true
		}
	}
	if got := fingerprint(all); got != "sha256:b30886b12f1eb2b1" {
		t.Fatalf("fold-input wire fingerprint changed: %s", got)
	}
}
