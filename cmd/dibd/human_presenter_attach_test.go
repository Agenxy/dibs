// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/ledger"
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

// Reopen a real encrypted ledger without any new mail dispatch in this run.
// The unavailable native boundary is fake; the first authenticated HTTPS
// attachment is what must allocate its previously absent delivery projection.
func coldPresenterEngine(t *testing.T, dir string) (*engine.Engine, context.Context, func()) {
	t.Helper()
	box, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	journal, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), "cold-presenter", box)
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState("cold-presenter", core.DefaultLimits())
	if _, err := journal.Replay(state); err != nil {
		t.Fatal(err)
	}
	e := engine.New(state, journal, nil)
	e.SetHumanNotifier(&attachScreen{}) // no usable local screen, no real OS calls
	if err := e.SetHumanPostingStore(dir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	go e.Run(ctx)
	stop := sync.OnceFunc(func() {
		cancel()
		<-e.Done()
		if err := journal.Close(); err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(stop)
	return e, ctx, stop
}

func TestHumanPresenterColdFirstAttachWithoutReceipts(t *testing.T) {
	for _, kind := range []string{"ask", "contact"} {
		for _, file := range []string{"missing", "unreadable", "foreign-epoch"} {
			t.Run(kind+"-"+file, func(t *testing.T) {
				dir := t.TempDir()
				e, ctx, stop := coldPresenterEngine(t, dir)
				human, _, err := e.HumanAgent(ctx)
				if err != nil {
					t.Fatal(err)
				}
				reg, err := e.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "cold-sender", Nonce: "cold-sender"})
				if err != nil || reg["token"] == nil {
					t.Fatalf("register: %v %v", reg, err)
				}
				to := human
				if kind == "contact" {
					worker, err := e.Do(ctx, &core.Op{
						Kind: core.OpRegister, Name: "cold-worker", Nonce: "cold-worker", AgentKind: core.KindPersistent,
						PID: 424242, SessionID: "cold-fixture-session", Agent: &core.AgentInfo{Harness: "fixture terminal"},
					})
					if err != nil || worker["token"] == nil {
						t.Fatalf("worker: %v %v", worker, err)
					}
					if _, err := e.Do(ctx, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"cold-worker"}}); err != nil {
						t.Fatal(err)
					}
					to = "cold-worker"
				}
				sent, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: reg["token"].(string), To: to, MsgType: core.MsgRequest, Body: "cold fixture request"})
				if err != nil || sent["msg_serial"] == nil {
					t.Fatalf("send: %v %v", sent, err)
				}
				if kind == "contact" {
					// Seed the accepted durable contact op, as an older daemon left
					// it. Fresh registration's automatic contact grace is irrelevant
					// to the cold first-attach path under test.
					if _, err := e.Do(ctx, &core.Op{Kind: core.OpContactEscalate, MsgSerial: sent["msg_serial"].(uint64)}); err != nil {
						t.Fatal("record fixture contact:", err)
					}
				}
				pending, err := e.PendingForHuman(ctx)
				if err != nil || len(pending) != 1 {
					t.Fatalf("fixture did not create one pending %s: %v %v", kind, pending, err)
				}
				want := pending[0].Serial
				if kind == "contact" && pending[0].Contact == nil {
					t.Fatal("fixture did not create a contact")
				}
				stop()
				path := filepath.Join(dir, "human-posting-receipts.json")
				switch file {
				case "missing":
					if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
				case "unreadable":
					if err := os.WriteFile(path, []byte("not-json"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "foreign-epoch":
					if err := os.WriteFile(path, []byte(`{"node":"another-board","through":0,"posted":{}}`), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				restored, ctx2, _ := coldPresenterEngine(t, dir)
				h := joinedHumanHarnessOnEngine(t, restored)
				enrollHostHuman(t, h)
				feed := h.attach(ctx2, h.session())
				if n := next(t, feed); n.Serial != want || (kind == "contact" && n.Contact == nil) {
					t.Fatalf("cold first attach lost %s: %+v", kind, n)
				}
			})
		}
	}
}
