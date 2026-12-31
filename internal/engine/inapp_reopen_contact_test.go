// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/logs"
)

type reopenContactFixture struct {
	e         *Engine
	ctx       context.Context
	cancel    context.CancelFunc
	ledger    *memLedger
	opened    chan []string
	recipient string
	sender    string
	created   uint64
	joined    chan struct{}
}

// All app and process observations belong to this fixture; the send, wake
// decision, open callback and eventual contact op follow production paths.
func newReopenContactFixture(t *testing.T) reopenContactFixture {
	t.Helper()
	const cli = "6336088d-1111-4222-8333-444455556666"
	const local = "local_08697f65-6786-4c61-96f8-9af1aa07b24e"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	writeReopenContactSession(t, home, cli, local)
	app := &fakeApp{}
	app.install(t)
	opened := make(chan []string, 4)
	shower.Open = func(argv []string) error { opened <- argv; return nil }
	led := &memLedger{}
	e := New(core.NewState("reopen-contact", core.DefaultLimits()), led, deadProber{})
	e.SetHumanNotifier(noContactDesktop{})
	ctx, cancel := context.WithCancel(context.Background())
	joined := make(chan struct{})
	go func() { e.Run(ctx); close(joined) }()
	t.Cleanup(func() { cancel(); <-joined })
	stopWakeTimersOnCleanup(t, e)
	f := reopenContactFixture{e: e, ctx: ctx, cancel: cancel, ledger: led, opened: opened, joined: joined}
	worker := f.do(t, &core.Op{
		Kind: core.OpRegister, Name: "lead", Nonce: "reopen-contact-lead",
		SessionID: cli, AgentKind: core.KindPersistent,
		Agent: &core.AgentInfo{Harness: "Claude Code", Surface: harnessenv.ClaudeDesktop, CWD: t.TempDir()},
	})
	f.recipient = worker["token"].(string)
	if worker["agent_id"] != "lead" {
		t.Fatalf("setup: unexpected recipient: %v", worker)
	}
	f.do(t, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"lead"}})
	f.sender = f.do(t, &core.Op{Kind: core.OpRegister, Name: "asker", Nonce: "reopen-contact-asker"})["token"].(string)
	f.do(t, &core.Op{Kind: core.OpAckBoard, Token: f.sender})
	snapshot, err := e.query(ctx, func() core.Result {
		return core.Result{"created": e.state.Agents["lead"].CreatedSerial, "status": e.state.Agents["lead"].Status}
	})
	if err != nil || snapshot["status"] != core.StatusDormant {
		t.Fatalf("setup: recipient was not dormant: %v / %v", snapshot, err)
	}
	f.created = snapshot["created"].(uint64)
	return f
}

func TestClosedClaudeHighPriorityPostsContactWithoutOpening(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReopenContactFixture(t)
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		const appID = "local_457f4bd4-1cf6-4569-a500-c6c96c45e105"
		const link = "claude://code/continue?session=" + appID
		sidecars := filepath.Join(home, ".claude", "sessions")
		if err := os.MkdirAll(sidecars, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sidecars, "12345.json"), []byte(
			`{"pid":0,"sessionId":"6336088d-1111-4222-8333-444455556666","hostSessionId":"`+appID+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if r, err := f.e.GrantRole(f.ctx, "asker", core.RoleCoordinator); err != nil || r["error"] != nil {
			t.Fatalf("grant coordinator for diagnose_wake: %v / %v", r, err)
		}
		posted := make(chan humanask.Message, 1)
		f.e.SetHumanNotifier(firstContactDesktop{detailed: true, posted: posted})
		sent := f.do(t, &core.Op{
			Kind: core.OpSendMessage, Token: f.sender, To: "lead",
			MsgType: core.MsgRequest, RequestPriority: "high", Body: "PRIVATE-CLOSED-CLAUDE-ASK",
		})
		serial := sent["msg_serial"].(uint64)
		synctest.Sleep(time.Second)
		synctest.Wait()
		select {
		case n := <-posted:
			if n.Contact == nil || n.Contact.Message != serial || n.Contact.Sender != "asker" || n.Contact.Recipient != "lead" ||
				n.Contact.OpenURL != link || n.Body != "" {
				t.Fatalf("closed session contact metadata: %+v", n.Contact)
			}
		default:
			t.Error("a high-priority send to a closed Claude session posted no immediate contact alert")
		}
		select {
		case argv := <-f.opened:
			t.Fatalf("ended Claude session navigated: %v", argv)
		default:
		}
		note := f.e.SendDeliveryNoteFor(f.ctx, "lead", serial)
		if !strings.Contains(note, "was posted") || !strings.Contains(note, link) {
			t.Errorf("sender note omitted the posted receipt or app session: %s", note)
		}
		diag, err := f.e.DiagnoseWake(f.ctx, f.sender, "lead")
		attempt, _ := diag["last_attempt"].(wakeDiagnostic)
		contact, _ := diag["contact_escalation"].(core.Result)
		if err != nil || attempt.Outcome != "no_background_input_route" || diag["app_session"] != appID ||
			contact["state"] != "posted" || contact["msg_serial"] != serial {
			t.Errorf("wake diagnosis omitted the contact receipt: %v / %v", diag, err)
		}
		inbox, err := f.e.Inbox(f.ctx, f.sender)
		raw, _ := json.Marshal(inbox)
		if err != nil || !strings.Contains(string(raw), "was posted for the person") || !strings.Contains(string(raw), link) {
			t.Errorf("sender never received the posted contact alert and link: %v / %v", inbox, err)
		}
	})
}

func TestClosedClaudePostsOnceForTheBindingEvenAfterRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReopenContactFixture(t)
		posted := make(chan humanask.Message, 4)
		f.e.SetHumanNotifier(firstContactDesktop{detailed: true, posted: posted})
		const senderSession = "fixture-contact-sender"
		f.do(t, &core.Op{Kind: core.OpBindSession, Token: f.sender, SessionID: senderSession})
		send := func() uint64 {
			r := f.do(t, &core.Op{
				Kind: core.OpSendMessage, Token: f.sender, To: "lead",
				MsgType: core.MsgRequest, RequestPriority: "high", Body: "fixture request",
			})
			synctest.Sleep(time.Second)
			synctest.Wait()
			return r["msg_serial"].(uint64)
		}
		first := send()
		var initial humanask.Message
		select {
		case initial = <-posted:
			if initial.Contact == nil || initial.Contact.Message != first {
				t.Fatalf("initial alert did not identify the first request: %+v", initial)
			}
		default:
			t.Fatal("setup: no human alert for the initial outage")
		}
		synctest.Sleep(core.ContactWindow)
		second := send()
		select {
		case duplicate := <-posted:
			t.Errorf("another alert posted for the same unresolved Claude outage: %+v", duplicate.Contact)
		default:
		}
		snapshot, err := f.e.query(f.ctx, func() core.Result {
			m := f.e.state.Messages[first]
			c := f.e.state.Contacts[m.ContactEscalatedAt]
			return core.Result{
				"first": m.ContactEscalatedAt, "second": f.e.state.Messages[second].ContactEscalatedAt,
				"count": c.Count, "posted": !c.NotifiedAt.IsZero(),
			}
		})
		if err != nil || snapshot["first"] != snapshot["second"] || snapshot["count"] != 2 || snapshot["posted"] != true {
			t.Errorf("later mail did not join the posted outage alert: %v / %v", snapshot, err)
		}
		stop, err := f.e.HookPoll(f.ctx, senderSession, "Stop", "", false, false)
		if err != nil || stop["decision"] == "block" || strings.Contains(fmt.Sprint(stop), "contact alert") {
			t.Errorf("the sender's contact receipt interrupted Stop: %v (%v)", stop, err)
		}
		assertSenderContactReceipt(t, f.e, f.ctx, f.sender, second, snapshot["first"].(uint64))
		if _, err := f.e.Inbox(f.ctx, f.recipient); err != nil {
			t.Fatal(err)
		}
		f.do(t, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"lead"}})
		synctest.Sleep(contactActivityGrace + time.Second)
		third := send()
		select {
		case next := <-posted:
			t.Fatalf("reading the old mail renewed the alert for the same binding: %+v", next)
		default:
		}
		onLoop(t, f.ctx, f.e, func(st *core.State) {
			if m := st.Messages[third]; !unreadContactAsk(m) || m.ContactEscalatedAt != 0 {
				t.Errorf("quiet contact changed recipient mail: %+v", m)
			}
		})
	})
}

func writeReopenContactSession(t *testing.T, home, cli, local string) {
	t.Helper()
	dir := filepath.Join(home, "Library", "Application Support", "Claude", "claude-code-sessions", "a", "o")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(map[string]any{"sessionId": local, "cliSessionId": cli, "isArchived": false})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, local+".json"), record, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f reopenContactFixture) do(t *testing.T, op *core.Op) core.Result {
	t.Helper()
	r, err := f.e.Do(f.ctx, op)
	if err != nil || r["error"] != nil {
		t.Fatalf("setup %s failed: %v / %v", op.Kind, r, err)
	}
	return r
}

func TestEndedClaudeWaitsWithoutNavigatingAndRetainsMail(t *testing.T) {
	for _, kind := range []string{core.MsgRequest, core.MsgNotify} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testEndedClaudeWaitsWithoutNavigatingAndRetainsMail(t, kind) })
		})
	}
}

func testEndedClaudeWaitsWithoutNavigatingAndRetainsMail(t *testing.T, kind string) {
	f := newReopenContactFixture(t)
	const private = "PRIVATE-BACKGROUND-WAIT-MAIL"
	sent := f.do(t, &core.Op{Kind: core.OpSendMessage, Token: f.sender, To: "lead", MsgType: kind, Body: private})
	// The real send goes through the finite arrival batch. Observe its
	// published result rather than calling the wake decision by hand.
	synctest.Sleep(3 * time.Second)
	synctest.Wait()
	board, err := f.e.Board(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	alerts, ok := board["app_binding_alerts"].([]core.Result)
	if !ok || len(alerts) != 1 || alerts[0]["reason"] != "waiting-thread-open" {
		diagnosis, err := f.e.query(f.ctx, func() core.Result {
			l := f.e.state.Agents["lead"]
			return core.Result{
				"status": l.Status, "surface": surfaceOf(l), "live": f.e.contactLooksLive(l),
				"route": f.e.hasWakeRoute(l), "socket": f.e.socketOwnsDelivery(l), "mail": f.e.hasBlockingMail(l.ID),
				"policy": f.e.WakePolicy(),
			}
		})
		t.Fatalf("ended session has no honest wait diagnosis: %v setup=%v err=%v", board["app_binding_alerts"], diagnosis, err)
	}
	found := false
	for _, row := range board["agents"].([]map[string]any) {
		if row["id"] == "lead" {
			found = row["app_wait_reason"] == "waiting for its thread to be opened"
		}
	}
	if !found {
		t.Fatal("board row omitted the waiting reason")
	}
	raw, err := json.Marshal(board)
	if err != nil || strings.Contains(string(raw), private) {
		t.Fatal("board leaked private mail")
	}
	select {
	case argv := <-f.opened:
		t.Fatalf("ended Claude session navigated: %v", argv)
	default:
	}
	serial := sent["msg_serial"].(uint64)
	snapshot, err := f.e.query(f.ctx, func() core.Result {
		m := f.e.state.Messages[serial]
		return core.Result{"retained": m != nil && m.Body == private, "contacts": len(f.e.state.Contacts)}
	})
	wantContacts := 0
	if kind == core.MsgRequest {
		wantContacts = 1
	}
	if err != nil || snapshot["retained"] != true || snapshot["contacts"] != wantContacts {
		t.Fatalf("wait dropped mail or misclassified the contact: %v %v", snapshot, err)
	}
	// A later authenticated read reaches the retained mail and removes the
	// obsolete wait label without any navigation or claim that it was read earlier.
	inbox, err := f.e.Inbox(f.ctx, f.recipient)
	if err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(inbox)
	if err != nil || !strings.Contains(string(raw), private) {
		t.Fatalf("retained mail unavailable on return: %v %v", inbox, err)
	}
	board, err = f.e.Board(f.ctx)
	if err != nil || board["app_binding_alerts"] != nil {
		t.Fatalf("fresh contact retained obsolete wait: %v %v", board["app_binding_alerts"], err)
	}
}

func TestNewColdClaudeAskGetsContactDespiteAnAlreadyNotifiedGroup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newReopenContactFixture(t)
		ring := logs.NewRing(32)
		previous := slog.Default()
		slog.SetDefault(slog.New(logs.NewHandler(slog.NewTextHandler(io.Discard, nil), ring)))
		t.Cleanup(func() { slog.SetDefault(previous) })
		posted := make(chan humanask.Message, 4)
		f.e.SetHumanNotifier(firstContactDesktop{detailed: true, posted: posted})
		send := func(to string) uint64 {
			return f.do(t, &core.Op{
				Kind: core.OpSendMessage, Token: f.sender, To: to, MsgType: core.MsgRequest,
				RequestPriority: "high", Body: "PRIVATE-COLD-ASK",
			})["msg_serial"].(uint64)
		}
		old := send("lead")
		synctest.Sleep(time.Second)
		synctest.Wait()
		select {
		case n := <-posted:
			if n.Contact == nil || n.Contact.Message != old {
				t.Fatalf("setup: wrong previous contact: %+v", n.Contact)
			}
		default:
			t.Fatal("setup: no previous diagnosed contact")
		}
		if _, err := f.e.Inbox(f.ctx, f.recipient); err != nil {
			t.Fatal(err)
		}
		f.do(t, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"lead"}})
		synctest.Sleep(contactActivityGrace + time.Second)

		const newCLI = "6336088d-1111-4222-8333-444455558888"
		const newApp = "local_08697f65-6786-4c61-96f8-9af1aa07b250"
		writeReopenContactSession(t, os.Getenv("HOME"), newCLI, newApp)
		f.do(t, &core.Op{Kind: core.OpBindSession, Token: f.recipient, SessionID: newCLI})
		f.do(t, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"lead"}})
		synctest.Sleep(contactActivityGrace + time.Second)
		onLoop(t, f.ctx, f.e, func(st *core.State) {
			lead := st.Agents["lead"]
			if !lead.SessionIsCurrent(newCLI) || lead.Status != core.StatusDormant {
				t.Fatalf("setup: new Claude seat was not bound and dormant: %+v", lead)
			}
		})

		const otherSession = "6336088d-1111-4222-8333-444455557777"
		f.do(t, &core.Op{
			Kind: core.OpRegister, Name: "other", Nonce: "cold-contact-other", SessionID: otherSession,
			Agent: &core.AgentInfo{Harness: "Claude Code", Surface: harnessenv.ClaudeDesktop},
		})
		group, detach, relayAttachErr := f.e.AttachHumanRelay()
		if relayAttachErr != nil {
			t.Fatal(relayAttachErr)
		}
		onLoop(t, f.ctx, f.e, func(st *core.State) {
			if c := st.Contacts[st.Messages[old].ContactEscalatedAt]; c == nil || c.ResolvedAt.IsZero() {
				t.Error("setup: previous individual contact is still open")
			}
			f.e.claudeColdBoot = time.Now()
			a := st.Agents["other"]
			if _, err := f.e.applyAndLedger(&core.Op{
				Kind: core.OpSendMessage, AgentID: "asker",
				To: a.ID, MsgType: core.MsgNotify, Body: "existing cold mailbox",
			}, time.Now()); err != nil {
				t.Errorf("setup: existing cold mailbox: %v", err)
			}
			f.e.applyColdClaude([]claudeColdCandidate{{
				ClaudeColdSeat: core.ClaudeColdSeat{
					Agent: a.ID, CreatedSerial: a.CreatedSerial,
					Session: otherSession, AppSession: "local_08697f65-6786-4c61-96f8-9af1aa07b24f",
				},
				checkedAt: time.Now(),
			}}, time.Now())
		})
		select {
		case n := <-group:
			if !strings.Contains(n.Body, "1 Claude Desktop seats cold") {
				t.Fatalf("setup: wrong initial grouped notice: %q", n.Body)
			}
		default:
			t.Fatal("setup: existing group did not notify the person")
		}
		detach()

		next := send("lead")
		synctest.Sleep(time.Second)
		synctest.Wait()
		select {
		case n := <-posted:
			if n.Contact == nil || n.Contact.Message != next || n.Body != "" {
				t.Fatalf("missing current contact metadata or leaked body: %+v", n.Contact)
			}
		default:
			t.Error("new ask discovered cold got no new contact for the person")
		}
		inbox, err := f.e.Inbox(f.ctx, f.sender)
		raw, _ := json.Marshal(inbox)
		if err != nil || !strings.Contains(string(raw), fmt.Sprintf("Message #%d to lead.", next)) ||
			!strings.Contains(string(raw), "was posted for the person") {
			t.Errorf("missing new sender contact evidence: %v", err)
		}
		later := send("lead")
		synctest.Sleep(time.Second)
		synctest.Wait()
		if len(posted) != 0 {
			t.Error("an unresolved individual contact posted again")
		}
		onLoop(t, f.ctx, f.e, func(st *core.State) {
			contact := st.Messages[next].ContactEscalatedAt
			if contact == 0 || contact == st.Messages[old].ContactEscalatedAt ||
				st.Messages[later].ContactEscalatedAt != contact {
				t.Error("later mail did not join the new unresolved contact")
			}
		})
		var waits int
		for _, record := range ring.Tail(0) {
			if record.Level == "INFO" && record.Attrs["agent"] == "lead" &&
				strings.Contains(record.Msg, "waiting for its thread to open") {
				waits++
			}
		}
		if waits != 2 {
			t.Errorf("Claude wait logged %d times for two outages and three requests", waits)
		}

		select {
		case <-f.opened:
			t.Error("closed app was navigated")
		default:
		}
	})
}
