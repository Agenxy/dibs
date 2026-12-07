// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestGuestMailReadSurvivesRetentionAndCompaction(t *testing.T) {
	l, path := newLedger(t)
	st := core.NewState("test", core.DefaultLimits())
	for _, id := range []string{"sender", "guest", "unread"} {
		op := &core.Op{Kind: core.OpRegister, Name: id, NewToken: id, Nonce: id, AgentKind: core.KindPersistent}
		if id != "sender" {
			op.Agent = &core.AgentInfo{HostID: core.InvitationHostPrefix + id}
		}
		apply(t, st, l, op, t0)
	}
	serial := apply(t, st, l, &core.Op{
		Kind: core.OpSendMessage, Token: "sender", To: "guest", MsgType: core.MsgNotify, Body: "read before retention",
	}, t0)["msg_serial"].(uint64)
	apply(t, st, l, &core.Op{Kind: core.OpMarkDelivered, MsgSerials: []uint64{serial}}, t0.Add(time.Second))
	apply(t, st, l, &core.Op{Kind: core.OpAckMessage, Token: "guest", MsgSerial: serial}, t0.Add(2*time.Second))
	apply(t, st, l, &core.Op{Kind: core.OpSweep}, t0.Add(2*time.Hour))
	if st.Messages[serial] != nil {
		t.Fatal("setup: the read message survived retention")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	box, err := LoadOrCreateKey(filepath.Join(filepath.Dir(path), "key"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		journal, err := Open(path, "test", box)
		if err != nil {
			t.Fatal(err)
		}
		journal.KeepHistory(time.Hour)
		journal.clock = func() time.Time { return t0.Add(72 * time.Hour) }
		replayed := core.NewState("test", core.DefaultLimits())
		_, replayErr := journal.Replay(replayed)
		header, compacted := journal.Anchor()
		if err := journal.Close(); err != nil {
			t.Fatal(err)
		}
		if replayErr != nil || !compacted || !slices.Contains(header.Features, guestMailReadFeature) {
			t.Fatalf("missing compacted guest receipt feature: %v %v", header, replayErr)
		}
		if !replayed.Agents["guest"].GuestMailRead || replayed.Agents["unread"].GuestMailRead {
			t.Fatal("snapshot lost the distinction between a reader and an unread guest")
		}
	}
}

func TestLegacySnapshotRestoresOnlyReceiptsForTheCurrentGuest(t *testing.T) {
	dir := t.TempDir()
	box, err := LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState("test", core.DefaultLimits())
	state.Serial = 20
	for _, id := range []string{"read", "inherited", "predecessor", "unread", "local"} {
		a := &core.Agent{ID: id, CreatedSerial: 3}
		if id != "local" {
			a.Agent = &core.AgentInfo{HostID: core.InvitationHostPrefix + id}
		}
		state.Agents[id] = a
	}
	state.Messages[4] = &core.Message{Serial: 4, To: "read", DeliveredAt: 7}
	state.Messages[5] = &core.Message{Serial: 5, To: "inherited", DeliveredAt: 8, AdoptedAt: 9, AdoptedFrom: "other"}
	state.Messages[1] = &core.Message{Serial: 1, To: "predecessor", DeliveredAt: 2}
	state.Messages[6] = &core.Message{Serial: 6, To: "unread"}
	state.Messages[8] = &core.Message{Serial: 8, To: "local", DeliveredAt: 10}
	path := filepath.Join(dir, SnapshotName)
	h := SnapshotHeader{Serial: state.Serial, Node: state.NodeID, Head: genesis, Created: t0}
	if err := writeSnapshot(path, h, state, box); err != nil {
		t.Fatal(err)
	}
	header, got, ok, err := readSnapshot(path, box)
	if err != nil || !ok || slices.Contains(header.Features, guestMailReadFeature) {
		t.Fatalf("setup: expected legacy snapshot: %+v, %v", header, err)
	}
	for id, a := range got.Agents {
		if a.GuestMailRead != (id == "read") {
			t.Errorf("mail read evidence for %s = %v", id, a.GuestMailRead)
		}
	}
}
