// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestOperatorBindingRoundTripsThroughJournalAndSnapshot(t *testing.T) {
	l, path := newLedger(t)
	s := core.NewState("test", core.DefaultLimits())
	apply(t, s, l, &core.Op{
		Kind: core.OpRegister, Name: "operator", AgentKind: core.KindPersistent,
		Nonce: "human:scratch-account", NewToken: "old-operator-token",
	}, t0)
	apply(t, s, l, &core.Op{Kind: core.OpRegister, Name: "worker", NewToken: "worker-token"}, t0)
	ask := apply(t, s, l, &core.Op{
		Kind: core.OpSendMessage, Token: "worker-token", To: "operator",
		MsgType: core.MsgRequest, Body: "keep this request open",
	}, t0)["msg_serial"].(uint64)
	row := s.Agents["operator"]
	op := &core.Op{
		Kind: core.OpBindBoardHuman, HumanBindingOffline: true, AgentID: row.ID,
		HumanBinding: &core.HumanBinding{Row: row.ID, Created: row.CreatedSerial},
		MintedNonce:  "human:" + strings.Repeat("a", 64), NewToken: strings.Repeat("b", 64),
	}
	if err := s.Admit(op); err != nil {
		t.Fatal(err)
	}
	apply(t, s, l, op, t0)
	t.Run("raw replay", func(t *testing.T) {
		assertOperatorBindingCut(t, s, reopen(t, path), ask)
	})
	l.KeepHistory(time.Hour)
	l.clock = func() time.Time { return t0.Add(2 * time.Hour) }
	if _, err := l.Replay(core.NewState("test", s.Limits)); err != nil {
		t.Fatal(err)
	}
	anchor, present := l.Anchor()
	if !present || !slices.Contains(anchor.Features, core.FeatureBoardHumanBind) {
		t.Fatal("compaction lost the operator binding's reader requirement")
	}
	assertOperatorBindingCut(t, s, reopen(t, path), ask)
}

func assertOperatorBindingCut(t *testing.T, live, restored *core.State, ask uint64) {
	t.Helper()
	binding := restored.HumanBinding
	row, message := restored.BoundHuman(), restored.Messages[ask]
	if binding == nil || *binding != *live.HumanBinding || row == nil || row.ID != binding.Row ||
		row.Token != live.BoundHuman().Token || restored.AgentByToken("old-operator-token") != nil ||
		restored.Nonces["human:scratch-account"] != "" || restored.Serial != live.Serial {
		t.Fatal("replay changed the binding, credential rotation or serial")
	}
	if message == nil || message.To != binding.Row || message.Terminal() ||
		message.Body != live.Messages[ask].Body || message.State != live.Messages[ask].State {
		t.Fatal("replay changed the original open request")
	}
}
