// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"fmt"
	"strings"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestVerifiedSocketPromptOfferIsFencedAtCommit(t *testing.T) {
	for _, replace := range []bool{false, true} {
		name := "before write settlement"
		if replace {
			name = "offer replaced after plan"
		}
		t.Run(name, func(t *testing.T) {
			e, id := boardWithAgent(t)
			ctx := t.Context()
			session := "sess-" + id
			result, err := e.query(ctx, func() core.Result { return core.Result{"token": e.state.Agents[id].Token} })
			if err != nil {
				t.Fatal(err)
			}
			token := result["token"].(string)
			sender := registerAgent(t, e, "prompt-sender")
			if _, err := e.HookPoll(ctx, session, "Stop", "", true, false); err != nil {
				t.Fatal(err)
			}
			send := func(body string) uint64 {
				return contactReplayDo(t, e, ctx, &core.Op{Kind: core.OpSendMessage, Token: sender, To: id, MsgType: core.MsgQuestion, Body: body})["msg_serial"].(uint64)
			}
			first := send("first-offered")
			offer, err := e.SocketOfferFor(ctx, token, session, "", false)
			if err != nil || !strings.Contains(fmtResult(offer), "first-offered") {
				t.Fatalf("setup: no offer: %v / %v", offer, err)
			}
			proof, err := e.NativeSocketPromptLookup(ctx, session, e.HostID(), NativeHookCustody{})
			identity, ok := proof["offer_identity"].(string)
			if err != nil || !ok || identity == "" || identity == offer["offer"] {
				t.Fatalf("expected private proof distinct from transport identity: %v", err)
			}
			second := send("second-unseen")
			plan, err := e.PrepareNativeHook(ctx, session, "UserPromptSubmit", e.HostID(), NativeHookCustody{}, identity)
			if err != nil || plan == nil || plan.prompt.evidence == nil {
				t.Fatalf("setup: could not plan the matched prompt: %v", err)
			}
			if replace {
				if _, err := e.SocketOfferFor(ctx, token, session, offer["offer"].(string), true); err != nil {
					t.Fatal(err)
				}
				if next, err := e.SocketOfferFor(ctx, token, session, "", false); err != nil || !strings.Contains(fmtResult(next), "second-unseen") {
					t.Fatalf("setup: socket offer did not change: %v / %v", next, err)
				}
			}
			out, err := e.PresentNativeHook(ctx, plan)
			got := fmtResult(out)
			if err != nil || !strings.Contains(got, fmt.Sprintf("read_mail(%d)", second)) || strings.Contains(got, fmt.Sprintf("read_mail(%d)", first)) != replace {
				t.Errorf("current proof omitted the wrong items: %q / %v", got, err)
			}
		})
	}
}
