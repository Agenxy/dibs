// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/procinfo"
)

func TestHeadlessBridgeRegistrationNamesItsHostingAgent(t *testing.T) {
	testHeadlessBridgeRegistration(t, false)
}

// A reconnect scan is advisory; even a real local connection's first call
// must classify its foreground identity while that scan is still pending.
func TestHeadlessIdentitySurvivesHeldReconnect(t *testing.T) {
	testHeadlessBridgeRegistration(t, true)
}

func testHeadlessBridgeRegistration(t *testing.T, holdReconnect bool) {
	t.Helper()
	root := t.TempDir()
	bridge := buildHeadlessBridgeFixture(t, root)
	image, err := os.ReadFile(bridge)
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(root, "Claude.app", "Contents", "MacOS", "Claude")
	if err := os.MkdirAll(filepath.Dir(app), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{app, filepath.Join(root, "codex"), filepath.Join(root, "agy"), filepath.Join(root, "claude")} {
		if err := os.WriteFile(path, image, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, executable, harness, repair string
		args                              []string
		hosted, noMetadata                bool
	}{
		{"Codex", "codex", "Codex", "", []string{"-c", "fixture=true", "exec", "resume", "app-server"}, true, false},
		{"Antigravity", "agy", "antigravity-client", "", []string{"--print", "fixture"}, true, false},
		{"Claude Code", "claude", "Claude Code", "", []string{"-p", "fixture"}, true, false},
		{"interactive Codex", "codex", "codex-mcp-client", "", []string{"resume", "thread", "exec"}, false, false},
		{"register without bridge metadata", "claude", "Claude Code", "", []string{"-p", "fixture"}, true, true},
		{"update", "claude", "Claude Code", "update", []string{"-p", "fixture"}, true, false},
		{"bind_session", "claude", "Claude Code", "bind_session", []string{"-p", "fixture"}, true, false},
		{"ambient binding", "claude", "Claude Code", "check_in", []string{"-p", "fixture"}, true, false},
		{"resume", "claude", "Claude Code", "resume", []string{"-p", "fixture"}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eng, replay := sessionRefreshEngine(t)
			trace := &engine.RequestStageTrace{}
			observed := func() {}
			socketDir := headlessFixtureSocket(t, eng, trace, nil, func(s *Server) {
				if holdReconnect && !tc.noMetadata {
					observed = holdHeadlessFixtureReconnect(t, s)
				}
			})
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			args := append([]string{"--tool-child", filepath.Join(root, tc.executable)}, tc.args...)
			cmd := procexec.Command(ctx, app, append(args, "--child", bridge, "--rpc", socketDir)...)
			cmd.Stderr = os.Stderr
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = in.Close(); _ = cmd.Wait() }()
			reader := bufio.NewReader(out)
			ready, err := reader.ReadString('\n')
			var pid int
			if _, scanErr := fmt.Sscan(ready, &pid); err != nil || scanErr != nil || pid <= 1 {
				t.Fatalf("invalid bridge readiness %q: %v / %v", ready, err, scanErr)
			}
			start, err := procinfo.Start(pid)
			if err != nil {
				t.Fatal(err)
			}
			host, err := eng.Do(ctx, &core.Op{
				Kind: core.OpRegister, Name: "hosting", PID: cmd.Process.Pid,
				Agent: &core.AgentInfo{Harness: "Claude Code", HostID: eng.HostID(), Surface: "claude-desktop"},
			})
			if err != nil || host["token"] == nil {
				t.Fatalf("register hosting agent: %v / %v", host, err)
			}
			meta := map[string]any{BridgePIDMetaKey: pid, BridgeStartMetaKey: procinfo.Stamp(start), SurfaceMetaKey: "claude-desktop"}
			if tc.noMetadata {
				delete(meta, BridgePIDMetaKey)
				delete(meta, BridgeStartMetaKey)
			}
			if tc.repair == "check_in" {
				meta[SessionMetaKey] = "119a51a8-e244-4424-bd12-3c0a7c497652"
			}
			call := func(name string, args map[string]any) map[string]any {
				t.Helper()
				request := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
					"name": name, "arguments": args, "_meta": meta,
				}}
				trace.Reset()
				if err := json.NewEncoder(in).Encode(request); err != nil {
					t.Fatal(err)
				}
				line, err := readHeadlessFixtureReply(reader, trace)
				if err != nil {
					t.Fatalf("%s RPC: %v", name, err)
				}
				var out struct {
					Result struct{ Content []struct{ Text string } }
				}
				if err := json.Unmarshal(line, &out); err != nil || len(out.Result.Content) == 0 {
					t.Fatalf("%s RPC: %s / %v", name, line, err)
				}
				var res map[string]any
				if err := json.Unmarshal([]byte(out.Result.Content[0].Text), &res); err != nil {
					t.Fatal(err)
				}
				return res
			}
			token, reg := registerHeadlessFixtureWorker(t, eng, call, tc.harness, tc.repair, pid)
			observed()
			worker := replay().Agents["worker"]
			if !tc.hosted {
				if worker.Agent.Surface != "unknown" || reg["binding_warning"] != nil {
					t.Fatalf("interactive Codex inherited an app or a host: %+v / %v", worker.Agent, reg["binding_warning"])
				}
				return
			}
			if worker.Agent.Surface != "headless" {
				t.Fatalf("replayed worker surface = %q, want headless", worker.Agent.Surface)
			}
			replies := []map[string]any{call("check_in", map[string]any{"token": token})}
			if reg != nil {
				replies = append(replies, reg)
			}
			for _, res := range replies {
				advice, _ := res["binding_warning"].(map[string]any)
				message, _ := advice["message"].(string)
				if advice["host_agent"] != "hosting" || !strings.Contains(message, "headlessly") ||
					!strings.Contains(message, "cannot wake") || !strings.Contains(message, "next run") {
					t.Fatalf("missing headless hosting advice: %v", advice)
				}
			}
			if res := call("update", map[string]any{"token": token, "title": "nested worker"}); res["ok"] != true {
				t.Fatalf("ordinary update failed: %v", res)
			}
			if got := replay().Agents["worker"].Agent.Surface; got != "headless" {
				t.Fatalf("inherited surface overwrote verified attribution on update: %q", got)
			}
			meta[BridgeStartMetaKey] = "wrong incarnation"
			if res := call("register", map[string]any{"name": "unverified", "harness": tc.harness}); res["token"] == nil || res["binding_warning"] != nil {
				t.Fatalf("registration with unverifiable ancestry should succeed without host attribution: %v", res)
			}
			assertHeadlessContact(t, eng, replay, host["token"].(string))
		})
	}
}

func holdHeadlessFixtureReconnect(t *testing.T, s *Server) func() {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	start := sync.OnceFunc(func() { close(entered) })
	t.Cleanup(func() { close(release) })
	s.bridges.batchProbe = func(ctx context.Context, _ []harnessenv.BridgeIncarnation) ([]harnessenv.BridgeObservation, error) {
		start()
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, context.DeadlineExceeded
	}
	return func() {
		t.Helper()
		select {
		case <-entered:
		default:
			t.Fatal("setup: real local request did not enter held reconnect observation")
		}
	}
}

func registerHeadlessFixtureWorker(
	t *testing.T, eng *engine.Engine, call func(string, map[string]any) map[string]any, harness, repair string, pid int,
) (string, map[string]any) {
	t.Helper()
	if repair == "" {
		r := call("register", map[string]any{"name": "worker", "harness": harness, "pid": pid})
		token, _ := r["token"].(string)
		if token == "" {
			t.Fatalf("setup: register worker: %v", r)
		}
		return token, r
	}
	// The old registration had no daemon-verifiable ancestry. The new call
	// comes from the real fixture's kernel-attested local connection.
	r, err := eng.Do(t.Context(), &core.Op{
		Kind: core.OpRegister, Name: "worker", Nonce: "fixture-worker", AgentKind: core.KindPersistent,
		Agent: &core.AgentInfo{HostID: eng.HostID(), Harness: harness, Surface: harnessenv.ClaudeDesktop},
	})
	token, _ := r["token"].(string)
	if err != nil || token == "" {
		t.Fatalf("setup: register unattributed worker: %v / %v", r, err)
	}
	if repair == "resume" {
		resumed := call(repair, map[string]any{"nonce": "fixture-worker", "resume_id": "fixture-resume"})
		token, _ = resumed["token"].(string)
		if token == "" {
			t.Fatalf("setup: resume worker: %v", resumed)
		}
		return token, nil
	}
	args := map[string]any{"token": token}
	if repair == "bind_session" {
		args["session_id"] = "e378cb45-03b5-4667-938b-6abb4545397d"
	}
	if got := call(repair, args); (repair != "check_in" && got["ok"] != true) || got["error"] != nil {
		t.Fatalf("setup: %s worker: %v", repair, got)
	}
	return token, nil
}

func assertHeadlessContact(t *testing.T, eng *engine.Engine, replay func() *core.State, hostToken string) {
	t.Helper()
	ctx := t.Context()
	sender, err := eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "sender"})
	if err != nil || sender["token"] == nil {
		t.Fatalf("register sender: %v / %v", sender, err)
	}
	secret := "private request text from sender"
	events, unsubscribe := eng.Subscribe(0)
	defer unsubscribe()
	eng.SetWakePolicy(engine.WakeNone)
	for i := range 2 {
		if i == 1 {
			eng.SetWakePolicy(engine.WakeAll)
		}
		res, err := eng.Do(ctx, &core.Op{
			Kind: core.OpSendMessage, Token: sender["token"].(string), To: "worker", MsgType: core.MsgRequest, Body: secret,
		})
		if err != nil || res["ok"] != true || !strings.Contains(fmt.Sprint(res["note"]), "headlessly under hosting") {
			t.Fatalf("send to headless worker: %v / %v", res, err)
		}
	}
	waitForHostedContact(t, events)
	// This writer read runs after the whole burst decision, including the
	// coalesced request that advances the ledger without publishing an event.
	if pending, err := eng.PendingForHuman(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("headless mail should not reach the human relay: %v / %v", pending, err)
	}
	state := replay()
	if len(state.Contacts) != 1 {
		t.Fatalf("want one contact record for both requests: %v", state.Contacts)
	}
	for _, contact := range state.Contacts {
		if contact.Count != 2 || contact.Reason != "headless_hosted" || !contact.NotifiedAt.IsZero() {
			t.Fatalf("contact should name the headless cause without a human posting: %+v", contact)
		}
	}
	update, err := eng.Do(ctx, &core.Op{Kind: core.OpAckBoard, Token: hostToken, MailboxPage: true})
	news := fmt.Sprint(update["agent_updates"])
	if err != nil || !strings.Contains(news, `"worker" is running headlessly under "hosting"`) || strings.Contains(news, secret) {
		t.Fatalf("host should see one metadata-only contact: %q / %v", news, err)
	}
}

func waitForHostedContact(t *testing.T, events <-chan core.Event) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		select {
		case ev := <-events:
			if ev.Type == "contact.escalated" && ev.Agent == "worker" {
				if ev.To != "hosting" {
					t.Fatalf("contact routed to %q, want hosting agent", ev.To)
				}
				return
			}
		case <-timer.C:
			t.Fatal("real send did not produce a contact event for the headless worker")
		}
	}
}

func buildHeadlessBridgeFixture(t *testing.T, root string) string {
	t.Helper()
	bridge := filepath.Join(root, "dibs")
	if out, err := exec.Command("go", "build", "-o", bridge, "../harnessenv/testdata/appshell").CombinedOutput(); err != nil {
		t.Fatalf("build process fixture: %v: %s", err, out)
	}
	return bridge
}

func headlessFixtureSocket(
	t *testing.T, eng *engine.Engine, trace *engine.RequestStageTrace, requestDone chan<- struct{},
	configure ...func(*Server),
) string {
	t.Helper()
	socketDir, err := os.MkdirTemp("", "dibs-uds-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	listener, err := localtransport.Listen(socketDir)
	if err != nil {
		t.Fatal(err)
	}
	handler := New(eng)
	for _, setup := range configure {
		setup(handler)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requestDone != nil {
			defer close(requestDone)
		}
		ctx := engine.WithRequestStageTrace(r.Context(), trace)
		handler.ServeHTTP(w, r.WithContext(ctx))
	}))
	_ = srv.Listener.Close()
	srv.Listener, srv.Config.ConnContext = listener, localtransport.ConnContext
	srv.Start()
	t.Cleanup(srv.Close)
	return socketDir
}

func readHeadlessFixtureReply(reader *bufio.Reader, trace *engine.RequestStageTrace) ([]byte, error) {
	line, err := reader.ReadBytes('\n')
	if err != nil {
		return nil, fmt.Errorf("fixture exited (%s): %w", trace, err)
	}
	if string(line) == "DIBS_FIXTURE_RPC_DEADLINE\n" {
		return nil, fmt.Errorf("five-second fixture RPC deadline (%s)", trace)
	}
	return line, nil
}

type deadlineFixtureLedger struct {
	engine.Ledger
	entered chan<- struct{}
	release <-chan struct{}
}

func (l deadlineFixtureLedger) Append(serial uint64, at time.Time, op *core.Op) error {
	if op.Kind == core.OpRegister {
		close(l.entered)
		<-l.release
	}
	return l.Ledger.Append(serial, at, op)
}

func TestHeadlessRegistrationDeadlineNamesBlockedPersistence(t *testing.T) {
	bridge := buildHeadlessBridgeFixture(t, t.TempDir())
	entered, release := make(chan struct{}), make(chan struct{})
	eng, replay := newSessionRefreshEngine(t, t.TempDir(), func(led engine.Ledger) engine.Ledger {
		return deadlineFixtureLedger{Ledger: led, entered: entered, release: release}
	})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	trace := &engine.RequestStageTrace{}
	requestDone := make(chan struct{})
	socketDir := headlessFixtureSocket(t, eng, trace, requestDone)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, bridge, "--rpc", socketDir)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"register","arguments":{"name":"worker"}}}` + "\n")
	trace.Reset()
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run RPC fixture: %v", err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("setup: real writer never reached the blocked ledger append")
	}
	reader := bufio.NewReader(strings.NewReader(string(out)))
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal("setup: missing bridge readiness:", err)
	}
	if _, err := readHeadlessFixtureReply(reader, trace); err == nil ||
		!strings.Contains(err.Error(), "five-second fixture RPC deadline (stage=persistence ") {
		t.Fatalf("blocked persistence deadline: %v", err)
	}
	// The HTTP caller must unwind while the writer still owns the op.
	select {
	case <-requestDone:
	case <-ctx.Done():
		t.Fatal("canceled HTTP request did not unwind while persistence was blocked")
	}
	unblock()
	if _, err := eng.Board(ctx); err != nil {
		t.Fatal("writer did not finish the accepted registration:", err)
	}
	if replay().Agents["worker"] == nil {
		t.Fatal("request cancellation lost an accepted registration")
	}
}
