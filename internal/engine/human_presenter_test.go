// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/notify"
)

// Only the native boundary is fake. Registration, host enrollment, sending,
// routing, posting receipts, answering and ledger replay use production paths.
type presenterNotifier struct {
	usable       atomic.Bool
	started      chan humanask.Message
	release      chan struct{}
	withdrawn    chan NotificationCleanup
	removed      chan NotificationCleanup
	cleanupState string
}

func (n *presenterNotifier) Available() bool { return n.usable.Load() }

func (n *presenterNotifier) Presentation() notify.Presentation                     { return notify.Presentation{} }
func (n *presenterNotifier) MessageDelivered(context.Context, string, uint64) bool { return false }
func (n *presenterNotifier) RemoveMessages(node string, serials []uint64) notify.Cleanup {
	n.removed <- NotificationCleanup{Node: node, Serials: append([]uint64(nil), serials...)}
	return notify.Cleanup{State: "requested", BestEffort: true}
}

func (n *presenterNotifier) WithdrawBanners(node string, serials []uint64) notify.Cleanup {
	n.withdrawn <- NotificationCleanup{Node: node, Serials: append([]uint64(nil), serials...)}
	return notify.Cleanup{State: n.cleanupState, BestEffort: true}
}

func (n *presenterNotifier) Ask(m humanask.Message) (humanask.Answer, error) {
	n.started <- m
	<-n.release
	return humanask.Answer{}, nil
}

func newPresenterNotifier(t *testing.T, usable bool) *presenterNotifier {
	t.Helper()
	n := &presenterNotifier{started: make(chan humanask.Message, 32), release: make(chan struct{}), withdrawn: make(chan NotificationCleanup, 64), removed: make(chan NotificationCleanup, 64), cleanupState: "requested"}
	n.usable.Store(usable)
	t.Cleanup(func() { close(n.release) })
	return n
}

type presenterRecord struct {
	op *core.Op
	at time.Time
}
type presenterLedger struct {
	records []presenterRecord
	limits  core.Limits
}

func (l *presenterLedger) Append(_ uint64, at time.Time, op *core.Op) error {
	// A non-nil empty selection must survive the real JSON op representation.
	data, err := json.Marshal(op)
	if err != nil {
		return err
	}
	var stored core.Op
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	l.records = append(l.records, presenterRecord{&stored, at})
	return nil
}

func (l *presenterLedger) replay(t *testing.T) *core.State {
	t.Helper()
	s := core.NewState("presenter-node", l.limits)
	for _, r := range l.records {
		if _, _, err := s.Apply(r.op, r.at); err != nil {
			t.Fatal("replay:", err)
		}
	}
	return s
}

func presenterEngine(t *testing.T, s *core.State, l *presenterLedger, n *presenterNotifier, store string) (*Engine, context.Context, func()) {
	t.Helper()
	if len(l.records) == 0 {
		l.limits = s.Limits
	}
	e := New(s, l, deadProber{})
	hasHuman := s.Nonces[humanNonce()] != ""
	e.SetHumanNotifier(n)
	if store != "" {
		if err := e.SetHumanPostingStore(store); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	go e.Run(ctx)
	stop := func() { cancel(); <-e.Done() }
	t.Cleanup(stop)
	if !hasHuman {
		if _, _, err := e.HumanAgent(ctx); err != nil {
			t.Fatal("setup human:", err)
		}
	} else if _, err := e.query(ctx, func() core.Result { return nil }); err != nil {
		t.Fatal("startup readiness:", err)
	}
	return e, ctx, stop
}

func presenterSetup(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("DIBS_DIR", t.TempDir())
	t.Setenv("DIBS_TEST_FORBID_APP_OPEN", "1")
}

func presenterSend(t *testing.T, e *Engine, ctx context.Context, kind, priority string) core.Result {
	t.Helper()
	if kind == core.MsgQuestion {
		priority = "" // questions do not accept the request/notify priority field
	}
	sender := registerAgent(t, e, "presenter-sender")
	human, _, err := e.HumanAgent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: human,
		MsgType: kind, RequestPriority: priority, Body: "fixture approval or alert",
	})
	if err != nil || r["msg_serial"] == nil {
		t.Fatalf("send: %v %v", r, err)
	}
	return r
}

func presenterWait(t *testing.T, ctx context.Context, n *presenterNotifier) humanask.Message {
	t.Helper()
	select {
	case m := <-n.started:
		return m
	case <-ctx.Done():
		t.Fatal("native boundary was not reached:", ctx.Err())
		return humanask.Message{}
	}
}

func TestHumanPresenterEnrollmentDoesNotSilenceLocal(t *testing.T) {
	for _, kind := range []string{core.MsgQuestion, core.MsgRequest, core.MsgNotify} {
		for _, route := range []string{"desktop", "relay", "none"} {
			t.Run(kind+"/"+route, func(t *testing.T) {
				presenterSetup(t)
				n := newPresenterNotifier(t, route != "none")
				e, ctx, _ := presenterEngine(t, core.NewState("presenter-node", core.DefaultLimits()), &presenterLedger{}, n, "")
				if r, err := e.HostCredentialByHuman(ctx, "add", "headless-mini", "headless mini"); err != nil || r["credential"] == nil {
					t.Fatalf("enroll: %v %v", r, err)
				}
				var feed <-chan HumanNotice
				if route == "relay" {
					var detach func()
					var relayAttachErr error
					feed, detach, relayAttachErr = e.AttachHumanRelay()
					if relayAttachErr != nil {
						t.Fatal(relayAttachErr)
					}
					t.Cleanup(detach)
				}
				sent := presenterSend(t, e, ctx, kind, "high")
				if sent["human_route"] != route {
					t.Fatalf("usable %s route silenced by enrollment: %v", route, sent)
				}
				serial := sent["msg_serial"].(uint64)
				switch route {
				case "desktop":
					m := presenterWait(t, ctx, n)
					if m.Serial != serial || (kind != core.MsgQuestion && m.Priority != "high") {
						t.Fatalf("wrong notice: %+v", m)
					}
					m.Receipt("posted")
				case "relay":
					select {
					case m := <-feed:
						if m.Serial != serial {
							t.Fatalf("wrong relay notice: %+v", m)
						}
					case <-ctx.Done():
						t.Fatal("no relay notice")
					}
					select {
					case <-n.started:
						t.Fatal("local notifier ran beside joined presenter")
					default:
					}
				case "none":
					pending, err := e.PendingForHuman(ctx)
					if err != nil || len(pending) != 1 || pending[0].Serial != serial {
						t.Fatalf("denied notifier lost pending mail: %v %v", pending, err)
					}
				}
				_, err := e.query(ctx, func() core.Result {
					m := e.state.Messages[serial]
					d := e.deliveryForHuman(m)
					if m.State != core.MsgStatePending || m.Consumed || m.RespondedAt != 0 {
						t.Errorf("posting settled mail: %+v", m)
					}
					if d.Posted != (route == "desktop") {
						t.Errorf("invented or lost posting receipt: %+v", d)
					}
					for _, receipt := range d.Receipts {
						if receipt.Shown != "unconfirmed" {
							t.Errorf("posting claimed visibility: %+v", receipt)
						}
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestHumanPresenterLateRelayTakesOverLocalAsk(t *testing.T) {
	for _, scenario := range []struct {
		posted  bool
		cleanup string
	}{{false, "requested"}, {true, "requested"}, {false, "failed"}, {true, "failed"}} {
		posted := scenario.posted
		t.Run(scenario.cleanup+"-"+map[bool]string{false: "posting-in-flight", true: "posted"}[posted], func(t *testing.T) {
			presenterSetup(t)
			n := newPresenterNotifier(t, true)
			n.cleanupState = scenario.cleanup
			e, ctx, _ := presenterEngine(t, core.NewState("presenter-node", core.DefaultLimits()), &presenterLedger{}, n, "")
			sent := presenterSend(t, e, ctx, core.MsgQuestion, "normal")
			serial := sent["msg_serial"].(uint64)
			m := presenterWait(t, ctx, n)
			if posted {
				m.Receipt("posted")
			}
			_, detach, relayAttachErr := e.AttachHumanRelay()
			if relayAttachErr != nil {
				t.Fatal(relayAttachErr)
			}
			defer detach()
			pending, err := e.PendingForHuman(ctx)
			if err != nil || len(pending) != 1 || pending[0].Serial != serial {
				t.Fatalf("late attachment failed to take over local ask: %v %v", pending, err)
			}
			select {
			case batch := <-n.withdrawn:
				if batch.Serials[0] != serial {
					t.Fatalf("wrong banner cleanup: %+v", batch)
				}
			case <-ctx.Done():
				t.Fatal("handover never withdrew local banner")
			}
			select {
			case <-n.removed:
				t.Fatal("handover cancelled a local reply window")
			default:
			}
			if !posted {
				m.Receipt("posted") // OS completion raced the handover, not an answer
				select {
				case <-n.withdrawn:
				case <-ctx.Done():
					t.Fatal("late local post escaped banner withdrawal")
				}
			}
			if err := e.AnswerAsHuman(ctx, serial, "answer", "fixture answer"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-n.removed:
			case <-ctx.Done():
				t.Fatal("settlement did not clean the old reply")
			}
			m.Receipt("posted") // another late receipt cannot reopen the settled ask
			if err := e.AnswerAsHuman(ctx, serial, "answer", "second answer"); err == nil {
				t.Fatal("a second presenter settled the same ask twice")
			}
			_, err = e.query(ctx, func() core.Result {
				stored := e.state.Messages[serial]
				if stored.State != core.MsgStateAnswered || stored.Response != "fixture answer" {
					t.Errorf("first answer changed: %+v", stored)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestHumanPresenterRecoversKnownUnpostedAskOnceAcrossRestart(t *testing.T) {
	presenterSetup(t)
	l := &presenterLedger{}
	store := t.TempDir()
	e, ctx, stop := presenterEngine(t, core.NewState("presenter-node", core.DefaultLimits()), l, newPresenterNotifier(t, false), store)
	if _, err := e.HostCredentialByHuman(ctx, "add", "headless-mini", "mini"); err != nil {
		t.Fatal(err)
	}
	sent := presenterSend(t, e, ctx, core.MsgRequest, "normal")
	serial := sent["msg_serial"].(uint64)
	stop()
	n := newPresenterNotifier(t, true)
	restored, ctx2, stop2 := presenterEngine(t, l.replay(t), l, n, store)
	// A concurrent first send automatically restores the human identity. That
	// setup must not claim the person read the existing pending ask.
	if _, _, err := restored.HumanAgent(ctx2); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.query(ctx2, func() core.Result {
		pending := restored.state.Messages[serial]
		if pending.DeliveredAt != 0 || pending.State != core.MsgStatePending {
			t.Errorf("fixture accidentally read/settled the ask at startup: %+v", pending)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m := presenterWait(t, ctx2, n)
	if m.Serial != serial {
		t.Fatalf("wrong recovered ask: %+v", m)
	}
	m.Receipt("posted")
	_, detach, relayAttachErr := restored.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	pending, err := restored.PendingForHuman(ctx2)
	if err != nil || len(pending) != 1 || pending[0].Serial != serial {
		t.Fatalf("joined host failed to take over recovered ask: %v %v", pending, err)
	}
	detach()
	stop2()
	n2 := newPresenterNotifier(t, true)
	final, ctx3, _ := presenterEngine(t, l.replay(t), l, n2, store)
	if _, err := final.query(ctx3, func() core.Result {
		if !final.deliveryForHuman(final.state.Messages[serial]).Posted {
			t.Error("positive posting receipt lost at restart")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-n2.started:
		t.Fatal("restart repeated the posted ask")
	default:
	}
}

func TestHumanPresenterEnrollmentDoesNotSilenceContact(t *testing.T) {
	presenterSetup(t)
	n := newPresenterNotifier(t, true)
	e, ctx, _ := presenterEngine(t, core.NewState("presenter-node", core.DefaultLimits()), &presenterLedger{}, n, "")
	if _, err := e.HostCredentialByHuman(ctx, "add", "headless-mini", "mini"); err != nil {
		t.Fatal(err)
	}
	sender := registerAgent(t, e, "contact-sender")
	reg, err := e.Do(ctx, &core.Op{
		Kind: core.OpRegister, Name: "worker", Nonce: "presenter-worker", AgentKind: core.KindPersistent,
		PID: 424242, SessionID: "fixture-session", Agent: &core.AgentInfo{Harness: "fixture terminal"},
	})
	if err != nil || reg["token"] == nil {
		t.Fatalf("register: %v %v", reg, err)
	}
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"worker"}}); err != nil {
		t.Fatal(err)
	}
	sent, err := e.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "worker", MsgType: core.MsgRequest,
		RequestPriority: "high", Body: "PRIVATE source mail",
	})
	if err != nil || sent["msg_serial"] == nil {
		t.Fatalf("send: %v %v", sent, err)
	}
	m := presenterWait(t, ctx, n)
	if m.Contact == nil || m.Contact.Message != sent["msg_serial"] || strings.Contains(m.Body, "PRIVATE") {
		t.Fatalf("wrong/private contact: %+v", m)
	}
	m.Receipt("posted")
}

func TestHumanPresenterIdentitySetupDoesNotReadPendingAsk(t *testing.T) {
	presenterSetup(t)
	l := &presenterLedger{}
	e, ctx, stop := presenterEngine(t, core.NewState("presenter-node", core.DefaultLimits()), l, newPresenterNotifier(t, false), "")
	sent := presenterSend(t, e, ctx, core.MsgRequest, "normal")
	serial := sent["msg_serial"].(uint64)
	stop()
	restored, ctx2, _ := presenterEngine(t, l.replay(t), l, newPresenterNotifier(t, false), "")
	if _, _, err := restored.HumanAgent(ctx2); err != nil {
		t.Fatal(err)
	}
	if _, err := restored.query(ctx2, func() core.Result {
		m := restored.state.Messages[serial]
		if m.DeliveredAt != 0 || m.State != core.MsgStatePending || m.Consumed {
			t.Errorf("automatic setup invented a human read: %+v", m)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestHumanPresenterConcurrentAttachAndSendKeepsOneSettlement(t *testing.T) {
	for i := range 16 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			presenterSetup(t)
			n := newPresenterNotifier(t, true)
			e, ctx, _ := presenterEngine(t, core.NewState("presenter-node", core.DefaultLimits()), &presenterLedger{}, n, "")
			if _, err := e.HostCredentialByHuman(ctx, "add", "joined-laptop", "laptop"); err != nil {
				t.Fatal(err)
			}
			start := make(chan struct{})
			type attachment struct {
				feed <-chan HumanNotice
				err  error
			}
			attached := make(chan attachment, 1)
			go func() {
				<-start
				feed, detach, relayAttachErr := e.AttachHumanRelay()
				defer detach()
				attached <- attachment{feed: feed, err: relayAttachErr}
				<-ctx.Done()
			}()
			close(start)
			sent := presenterSend(t, e, ctx, core.MsgQuestion, "")
			serial := sent["msg_serial"].(uint64)
			var feed <-chan HumanNotice
			select {
			case result := <-attached:
				if result.err != nil {
					t.Fatal(result.err)
				}
				feed = result.feed
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			pending, err := e.PendingForHuman(ctx)
			if err != nil {
				t.Fatal(err)
			}
			switch sent["human_route"] {
			case "desktop":
				m := presenterWait(t, ctx, n)
				if len(pending) != 1 || pending[0].Serial != serial || m.Serial != serial {
					t.Fatalf("joined handover lost the ask: %+v %+v", pending, m)
				}
				select {
				case <-n.withdrawn:
				case <-ctx.Done():
					t.Fatal("no local banner handover")
				}
				select {
				case m := <-feed:
					t.Fatalf("relay duplicated local place: %+v", m)
				default:
				}
				m.Receipt("posted")
			case "relay":
				if len(pending) != 1 || pending[0].Serial != serial {
					t.Fatalf("relay lost ask: %+v", pending)
				}
				select {
				case <-n.started:
					t.Fatal("local notifier also ran")
				default:
				}
			default:
				t.Fatalf("two usable presenters lost the ask: %v", sent)
			}
			answers := make(chan error, 2)
			for _, body := range []string{"first candidate", "second candidate"} {
				go func() { answers <- e.AnswerAsHuman(ctx, serial, "answer", body) }()
			}
			wins := 0
			for range 2 {
				select {
				case err := <-answers:
					if err == nil {
						wins++
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if wins != 1 {
				t.Fatalf("got %d settlements for one ask", wins)
			}
		})
	}
}

func TestHumanPresenterRecoverySkips250DeliveredNotifiesAnd15PostedAsks(t *testing.T) {
	for _, legacyDisk := range []bool{false, true} {
		t.Run(map[bool]string{false: "explicit-none-records", true: "v0.0.36-missing-post-epoch-records"}[legacyDisk], func(t *testing.T) {
			presenterRecoveryHistory(t, legacyDisk)
		})
	}
}

func presenterRecoveryHistory(t *testing.T, legacyDisk bool) {
	t.Helper()
	presenterSetup(t)
	l := &presenterLedger{}
	limits := core.DefaultLimits()
	limits.MaxMailboxDepth = 512 // fixture profile must retain the reported 268 rows
	n := newPresenterNotifier(t, false)
	e, ctx, stop := presenterEngine(t, core.NewState("presenter-node", limits), l, n, "")
	legacy := presenterSend(t, e, ctx, core.MsgRequest, "normal")["msg_serial"].(uint64)
	stop()
	store := t.TempDir()
	// Unknown asks older than the posting epoch are deliberately not replayed.
	e, ctx, stop = presenterEngine(t, l.replay(t), l, n, store)
	human, humanToken, err := e.HumanAgent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var notifications []uint64
	for group := range 16 {
		sender := registerAgent(t, e, "history-"+strconv.Itoa(group))
		for offset := range 16 {
			if len(notifications) == 250 {
				break
			}
			sent, err := e.Do(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: human, MsgType: core.MsgNotify,
				Body: "ordinary history " + strconv.Itoa(group*16+offset),
			})
			if err != nil || sent["msg_serial"] == nil {
				t.Fatalf("ordinary setup: %v %v", sent, err)
			}
			notifications = append(notifications, sent["msg_serial"].(uint64))
		}
	}
	if len(notifications) != 250 {
		t.Fatal("fixture did not create 250 ordinary notifies")
	}
	// Historical delivery uses the old real operation, whose fold stays frozen.
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: humanToken}); err != nil {
		t.Fatal(err)
	}
	posted := map[uint64]bool{}
	n.usable.Store(true)
	for group := range 3 {
		sender := registerAgent(t, e, "posted-history-"+strconv.Itoa(group))
		for range 5 {
			sent, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: sender, To: human, MsgType: core.MsgRequest, Body: "already posted fixture ask"})
			if err != nil || sent["msg_serial"] == nil {
				t.Fatalf("posted setup: %v %v", sent, err)
			}
			m := presenterWait(t, ctx, n)
			m.Receipt("posted")
			posted[m.Serial] = true
		}
	}
	n.usable.Store(false)
	unposted := map[uint64]bool{}
	sender := registerAgent(t, e, "unposted-history")
	for range 3 {
		sent, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: sender, To: human, MsgType: core.MsgRequest, Body: "known unavailable fixture ask"})
		if err != nil || sent["human_route"] != "none" {
			t.Fatalf("unposted setup: %v %v", sent, err)
		}
		unposted[sent["msg_serial"].(uint64)] = true
	}
	// Simulate the older automatic ack that labelled these unseen asks delivered.
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: humanToken}); err != nil {
		t.Fatal(err)
	}
	stop()
	if len(posted) != 15 || len(unposted) != 3 {
		t.Fatal("wrong history fixture")
	}
	var saved humanPostingFile
	if err := readHumanPostingFile(store+"/human-posting-receipts.json", &saved); err != nil {
		t.Fatal(err)
	}
	for serial := range unposted {
		if !legacyDisk && saved.Posted[serial] != "none" {
			t.Fatalf("known unavailable route was not saved: %d %+v", serial, saved)
		}
	}
	for serial := range posted {
		if saved.Posted[serial] != "desktop" {
			t.Fatalf("positive post was not saved: %d %+v", serial, saved)
		}
	}
	for _, serial := range notifications {
		if saved.Posted[serial] != "" {
			t.Fatal("ordinary notify gained a recovery record")
		}
	}
	if legacyDisk {
		// v0.0.36 saved ONLY affirmative posting. Its unavailable route was
		// memory-only: reproduce that exact on-disk shape, not a new none row.
		for serial := range unposted {
			delete(saved.Posted, serial)
		}
		if err := writeHumanPostingFile(store+"/human-posting-receipts.json", saved); err != nil {
			t.Fatal(err)
		}
	}
	state := l.replay(t)
	for serial := range unposted {
		if state.Messages[serial].State != core.MsgStateDelivered || state.Messages[serial].DeliveredAt == 0 {
			t.Fatal("old JSON ack fold stopped marking historical mail delivered")
		}
	}
	n2 := newPresenterNotifier(t, true)
	restored, ctx2, stop2 := presenterEngine(t, state, l, n2, store)
	last := time.Time{}
	for range 3 {
		m := presenterWait(t, ctx2, n2)
		if !unposted[m.Serial] {
			t.Fatalf("replayed ordinary/posted/unknown history: %+v (legacy %d)", m, legacy)
		}
		delete(unposted, m.Serial)
		if !last.IsZero() && time.Since(last) < humanRecoveryInterval/2 {
			t.Fatal("startup recovery burst instead of pacing")
		}
		last = time.Now()
		m.Receipt("posted")
	}
	if _, err := restored.query(ctx2, func() core.Result { return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-n2.started:
		t.Fatalf("more than three recovered: %+v", m)
	default:
	}
	stop2()
	n3 := newPresenterNotifier(t, true)
	final, ctx3, _ := presenterEngine(t, l.replay(t), l, n3, store)
	if _, err := final.query(ctx3, func() core.Result { return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case m := <-n3.started:
		t.Fatalf("second restart repeated a post: %+v", m)
	default:
	}
}

func TestHumanPresenterLegacyHighNotifyNeedsExplicitNone(t *testing.T) {
	presenterSetup(t)
	l := &presenterLedger{}
	store := t.TempDir()
	n := newPresenterNotifier(t, true)
	e, ctx, stop := presenterEngine(t, core.NewState("presenter-node", core.DefaultLimits()), l, n, store)
	human, humanToken, err := e.HumanAgent(ctx)
	if err != nil {
		t.Fatal(err)
	}
	sender := registerAgent(t, e, "legacy-priority")
	old := map[uint64]bool{}
	for range 3 {
		sent, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: sender, To: human, MsgType: core.MsgNotify, RequestPriority: "high", Body: "already shown legacy high notify"})
		if err != nil || sent["msg_serial"] == nil {
			t.Fatalf("setup legacy notify: %v %v", sent, err)
		}
		m := presenterWait(t, ctx, n)
		m.Receipt("posted")
		old[m.Serial] = true
	}
	n.usable.Store(false)
	sent, err := e.Do(ctx, &core.Op{Kind: core.OpSendMessage, Token: sender, To: human, MsgType: core.MsgNotify, RequestPriority: "high", Body: "explicitly unposted high notify"})
	if err != nil || sent["human_route"] != "none" {
		t.Fatalf("setup none: %v %v", sent, err)
	}
	want := sent["msg_serial"].(uint64)
	if _, err := e.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: humanToken}); err != nil {
		t.Fatal(err)
	}
	stop()
	var saved humanPostingFile
	if err := readHumanPostingFile(store+"/human-posting-receipts.json", &saved); err != nil {
		t.Fatal(err)
	}
	// All old versions omitted even successful high-notify posting records.
	// Their absence after the ASK epoch is not evidence that a notify was hidden.
	for serial := range old {
		delete(saved.Posted, serial)
	}
	if err := writeHumanPostingFile(store+"/human-posting-receipts.json", saved); err != nil {
		t.Fatal(err)
	}
	n2 := newPresenterNotifier(t, true)
	restored, ctx2, stop2 := presenterEngine(t, l.replay(t), l, n2, store)
	m := presenterWait(t, ctx2, n2)
	if m.Serial != want {
		t.Fatalf("replayed previously shown high notify %d; only explicit none %d may recover", m.Serial, want)
	}
	m.Receipt("posted")
	if _, err := restored.query(ctx2, func() core.Result { return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case extra := <-n2.started:
		t.Fatalf("extra high notify: %+v", extra)
	default:
	}
	stop2()
	n3 := newPresenterNotifier(t, true)
	final, ctx3, _ := presenterEngine(t, l.replay(t), l, n3, store)
	if _, err := final.query(ctx3, func() core.Result { return nil }); err != nil {
		t.Fatal(err)
	}
	select {
	case extra := <-n3.started:
		t.Fatalf("second restart repeated high notify: %+v", extra)
	default:
	}
}
