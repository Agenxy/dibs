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

func TestAntigravityApprovalEpisodeSurvivesSnapshot(t *testing.T) {
	l, path := newLedger(t)
	s := core.NewState("test", core.DefaultLimits())
	const conversation = "01a10520-0000-7000-8000-000000000097"
	apply(t, s, l, &core.Op{
		Kind: core.OpRegister, Name: "worker", NewToken: "worker", Nonce: "worker-nonce",
		AgentKind: core.KindPersistent, SessionID: conversation,
	}, t0)
	apply(t, s, l, &core.Op{Kind: core.OpRegister, Name: "sender", NewToken: "sender"}, t0)
	for _, token := range []string{"worker", "sender"} {
		apply(t, s, l, &core.Op{Kind: core.OpAckBoard, Token: token}, t0)
	}
	apply(t, s, l, &core.Op{Kind: core.OpAntigravityBinding, Token: "worker", SessionID: conversation}, t0)
	first := apply(t, s, l, &core.Op{
		Kind: core.OpSendMessage, Token: "sender", To: "worker", MsgType: core.MsgRequest, Body: "first",
	}, t0)["msg_serial"].(uint64)
	op := core.Op{Kind: core.OpAntigravityApprovalContact, MsgSerial: first, SessionID: conversation, AntigravityStep: 747}
	contact := apply(t, s, l, &op, t0)["contact_serial"].(uint64)
	posted := t0.Add(time.Minute)
	apply(t, s, l, &core.Op{Kind: core.OpContactNotified, ContactSerial: contact}, posted)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	box, err := LoadOrCreateKey(filepath.Join(filepath.Dir(path), "key"))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		reopened, err := Open(path, "test", box)
		if err != nil {
			t.Fatal(err)
		}
		reopened.KeepHistory(time.Hour)
		reopened.clock = func() time.Time { return t0.Add(48 * time.Hour) }
		s = core.NewState("test", core.DefaultLimits())
		if _, err := reopened.Replay(s); err != nil {
			t.Fatal(err)
		}
		anchor, ok := reopened.Anchor()
		if !ok || !slices.Contains(anchor.Features, "antigravity-approval-episode/v1") {
			t.Fatal("the snapshot lacks its approval reader requirement")
		}
		if err := reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
	c := s.LatestAntigravityApproval("worker", conversation)
	if c == nil || c.Serial != contact || c.Approval.Step != 747 || !c.NotifiedAt.Equal(posted) {
		t.Fatalf("replay lost approval identity or its receipt: %+v", c)
	}
	second, _, err := s.Apply(&core.Op{
		Kind: core.OpSendMessage, Token: "sender", To: "worker", MsgType: core.MsgRequest, Body: "second",
	}, posted.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	op.MsgSerial = second["msg_serial"].(uint64)
	joined, _, err := s.Apply(&op, posted.Add(time.Hour))
	if err != nil || joined["contact_serial"] != contact || joined["coalesced"] != true || c.Count != 2 {
		t.Fatalf("same approval did not join after compaction: %v / %v", joined, err)
	}
}
