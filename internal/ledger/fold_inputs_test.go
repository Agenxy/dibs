// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestRecordedFoldInputsNativeRawAndSnapshotTail(t *testing.T) {
	limits := core.DefaultLimits()
	limits.DefaultDeadline, limits.MaxDeadline, limits.MaxDeadlineDormant = 10*time.Minute, time.Hour, 48*time.Hour
	limits.AgentTTL = time.Minute
	led, path := newLedger(t)
	live := core.NewState("test", limits)
	write := func(op *core.Op, at time.Time) core.Result {
		t.Helper()
		op.Retention, op.Fold = core.PlanRetentionInputs(op, limits), core.PlanFoldInputs(op, limits)
		if err := live.Admit(op); err != nil {
			t.Fatal("native history admission:", op.Kind, err)
		}
		before := live.Serial
		result := apply(t, live, led, op, at)
		if live.Serial != before+1 {
			t.Fatal("setup: native history did not actually append:", op.Kind)
		}
		return result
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
		{"reader", 0, false}, {"reader", 1 << 30, false}, {"persistent", 1 << 30, false},
		{"reader", 0, true}, {"persistent", 1 << 30, true},
	} {
		write(&core.Op{Kind: core.OpSendMessage, Token: "writer", To: scenario.to,
			MsgType: core.MsgQuestion, Body: "native recorded clock", DeadlineSec: scenario.seconds,
			DeliveryStart: scenario.deferred}, t0.Add(time.Second))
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
	write(&core.Op{Kind: core.OpLinkEnqueue, Token: "writer-returned", LinkID: id, To: "remote@peer",
		LinkTransfer: &core.LinkTransfer{To: "remote"}, MsgType: core.MsgQuestion, Body: "native linked clock"}, t0.Add(6*time.Minute))
	transfer := live.BoardLinkMail[id].Pending[0]
	receipt := foldInputPeerReceipt(t, id, pin, transfer)
	write(&core.Op{Kind: core.OpLinkReceipt, LinkID: id, LinkedReceipt: &receipt}, t0.Add(7*time.Minute))
	if live.Messages[transfer.Origin].Deadline != t0.Add(7*time.Minute).Add(limits.MaxDeadlineDormant) ||
		len(live.BoardLinkMail[id].Pending) != 0 {
		t.Fatal("setup: receipt did not start its recorded clock and release the queue")
	}
	// gob decodes an empty slice as nil. Keep an actual pending transfer so
	// complete JSON equality tests policy replay, not that pre-existing codec
	// representation difference. No field is removed from the comparison.
	write(&core.Op{Kind: core.OpLinkEnqueue, Token: "writer-returned", LinkID: id, To: "remote@peer",
		LinkTransfer: &core.LinkTransfer{To: "remote"}, MsgType: core.MsgQuestion, Body: "actual pending linked transfer"}, t0.Add(8*time.Minute))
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
	retention901EqualState(t, retention901Replay(t, path, limits, true), live, limits)
	header, exists, err := SnapshotAnchor(path)
	info, statErr := os.Stat(path)
	if err != nil || !exists || header.Serial != live.Serial-1 || statErr != nil || info.Size() == 0 ||
		!slices.Contains(header.Features, core.FeatureFoldInputs) {
		t.Fatal("setup: actual default-window snapshot and nonempty tail missing:", header, err, statErr)
	}
	for _, current := range policies {
		retention901EqualState(t, retention901Replay(t, path, current, false), live, current)
	}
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
		{Kind: core.OpLinkPrepare, BoardLink: link}, {Kind: core.OpLinkConfirm, BoardLink: link},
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
