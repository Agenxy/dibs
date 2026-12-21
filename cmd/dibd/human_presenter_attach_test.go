// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/notify"
)

type attachScreen struct {
	usable  bool
	posted  chan humanask.Message
	release chan struct{}
}

func (s *attachScreen) Available() bool                   { return s.usable }
func (s *attachScreen) Presentation() notify.Presentation { return notify.Presentation{} }
func (s *attachScreen) Ask(m humanask.Message) (humanask.Answer, error) {
	m.Receipt("posted")
	s.posted <- m
	<-s.release
	return humanask.Answer{}, nil
}

func (*attachScreen) RemoveMessages(string, []uint64) notify.Cleanup {
	return notify.Cleanup{State: "requested", BestEffort: true}
}

func (*attachScreen) WithdrawBanners(string, []uint64) notify.Cleanup {
	return notify.Cleanup{State: "requested", BestEffort: true}
}

// This is the real first HTTPS stream attach, not a manually called projection.
// Moving AttachHumanRelay after initialHumanNotices loses the local ask: with
// zero relays that projection correctly refuses a handover. The test must then
// fail waiting for its initial notice, not pass by reading a later live send.
func TestHumanPresenterFirstJoinedAttachRoutesDeniedAndLocalAsks(t *testing.T) {
	for _, usable := range []bool{false, true} {
		t.Run(map[bool]string{false: "installed-permission-denied", true: "local-posted-before-first-attach"}[usable], func(t *testing.T) {
			screen := &attachScreen{usable: usable, posted: make(chan humanask.Message, 1), release: make(chan struct{})}
			t.Cleanup(func() { close(screen.release) })
			h := joinedHumanHarness(t, screen)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			human, _, err := h.eng.HumanAgent(ctx)
			if err != nil {
				t.Fatal(err)
			}
			reg, err := h.eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "first-attach-sender", Nonce: "first-attach-sender"})
			if err != nil || reg["token"] == nil {
				t.Fatalf("register: %v %v", reg, err)
			}
			token := reg["token"].(string)
			sent, err := h.eng.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: token, To: human, MsgType: core.MsgRequest, Body: "fixture request before first join"})
			if err != nil || sent["msg_serial"] == nil {
				t.Fatalf("send: %v %v", sent, err)
			}
			serial := sent["msg_serial"].(uint64)
			if usable {
				select {
				case m := <-screen.posted:
					if m.Serial != serial {
						t.Fatal("wrong local ask")
					}
				case <-ctx.Done():
					t.Fatal("local fake never posted")
				}
			}
			read := func() struct {
				Route, State string
				Posted       bool
			} {
				t.Helper()
				result, err := h.eng.ReadMail(ctx, token, serial, true)
				if err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(result["human_delivery"])
				if err != nil {
					t.Fatal(err)
				}
				var d struct {
					Route, State string
					Posted       bool
				}
				if err := json.Unmarshal(data, &d); err != nil {
					t.Fatal(err)
				}
				return d
			}
			if d := read(); !usable && (d.Route != "none" || d.State != "unavailable" || d.Posted) {
				t.Fatalf("denial stuck pending or invented posting: %+v", d)
			}
			enrollHostHuman(t, h)
			session := h.session()
			feed := h.attach(ctx, session)
			if n := next(t, feed); n.Serial != serial {
				t.Fatalf("first attach lost original request: %+v", n)
			}
			if h.eng.HumanRelays() != 1 {
				t.Fatal("real first stream did not count its relay")
			}
			if d := read(); d.Route != "relay" || (!usable && (d.State != "queued" || d.Posted)) {
				t.Fatalf("joined selection not reflected in board receipt: %+v", d)
			}
			auth := map[string]string{"Authorization": "Bearer " + session}
			code, out := h.post("/api/human/delivery", auth, map[string]any{"serial": serial, "state": "posted"})
			if code != http.StatusOK {
				t.Fatalf("joined posting receipt: HTTP%d %v", code, out)
			}
			if d := read(); d.Route != "relay" || d.State != "posted" || !d.Posted {
				t.Fatalf("joined post stayed pending: %+v", d)
			}
			code, out = h.post("/api/human/answer", auth, map[string]any{"serial": serial, "disposition": "deny"})
			if code != http.StatusOK {
				t.Fatalf("joined answer: HTTP%d %v", code, out)
			}
			code, _ = h.post("/api/human/answer", auth, map[string]any{"serial": serial, "disposition": "approve"})
			if code != http.StatusConflict {
				t.Fatalf("second answer settled again: HTTP%d", code)
			}
		})
	}
}
