// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

// A notice's age has to survive the restart that rebuilds it.
//
// Rebuilt outcomes retain their original timestamps for explicit views.
// A routine tool gives one pointer with no elapsed-time wording.
func TestARebuiltNoticeHasOneToolHintWithoutAnAge(t *testing.T) {
	answered := time.Unix(1700000000, 0)

	st := core.NewState("t", core.DefaultLimits())
	ap := func(op *core.Op) core.Result {
		r, _, err := st.Apply(op, answered)
		if err != nil {
			t.Fatalf("setup %s: %v", op.Kind, err)
		}
		return r
	}
	for _, n := range []string{"asker", "answerer"} {
		res := ap(&core.Op{Kind: core.OpRegister, Name: n, NewToken: "tok-" + n})
		id, _ := res["agent_id"].(string)
		ap(&core.Op{Kind: core.OpAckBoard, Token: st.Agents[id].Token})
	}
	q := ap(&core.Op{
		Kind: core.OpSendMessage, Token: st.Agents["asker"].Token, To: "answerer",
		MsgType: core.MsgQuestion, Body: "may I", DeadlineSec: 600,
	})
	ap(&core.Op{
		Kind: core.OpRespond, Token: st.Agents["answerer"].Token,
		MsgSerial: q["msg_serial"].(uint64), Disposition: "answer", Body: "yes",
	})

	// A cold engine over that state: the restart.
	e := &Engine{state: st}
	e.rebuildBlockingNotices()

	// Setup has to hold, or the assertion below is about nothing: the restart
	// must actually have restored a notice for the asker.
	if n := len(e.pendingNotices("asker")); n != 1 {
		t.Fatalf("the rebuild restored %d notice(s) for the asker, wanted 1: there is "+
			"no restored notice here to carry an age", n)
	}

	if got := e.takeNotices("asker"); len(got) != 1 || got[0].At.IsZero() {
		t.Fatal("the rebuilt outcome has no stable event timestamp")
	}
	if line := e.waiting("asker"); line == "" || strings.Contains(line, "has been waiting") {
		t.Fatalf("expected a neutral one-time tool hint for the outcome: %q", line)
	}
	if line := e.waiting("asker"); line != "" {
		t.Fatalf("the tool hinted at the rebuilt outcome twice: %q", line)
	}
}
