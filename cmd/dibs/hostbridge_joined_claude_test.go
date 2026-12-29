// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/engine"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/procinfo"
)

const (
	joinedClaudeHost   = "joined-desktop"
	joinedClaudeTarget = "fe306693-ee03-48c6-b9bb-3cddedee5409"
	joinedClaudeRelay  = "cd013e53-cf62-4ea0-9843-c74662df5970"
	joinedClaudeCold   = "local_joined-cold"
	joinedClaudeLive   = "local_joined-live"
	joinedClaudeLate   = "local_joined-late"
	joinedRelayOld     = "c3f5825a-58b1-4d84-9e59-ad4f78a7d918"
)

func TestJoinedClaudeDesktopRelayAndColdContact(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Claude session fixture requires verified Unix process starts")
	}
	for _, mode := range []string{"relay", "rebind", "human", "late-cold-seat"} {
		t.Run(mode, func(t *testing.T) { runJoinedClaudeDesktop(t, mode) })
	}
}

func TestJoinedClaudeDesktopDoesNotRebindAmbiguousLineage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Claude session fixture requires verified Unix process starts")
	}
	const otherPrior = "c3f5825a-58b1-4d84-9e59-ad4f78a7d919"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	eng := archivedCodexWakeEngine(t, "unrelated-host")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	observer, err := eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "observer"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GrantRole(ctx, "observer", core.RoleCoordinator); err != nil {
		t.Fatal(err)
	}
	credential, err := eng.HostCredentialByHuman(ctx, "add", joinedClaudeHost, "Joined desktop fixture")
	if err != nil {
		t.Fatal(err)
	}
	secret := credential["credential"].(string)
	joinedCtx, release, err := eng.AuthenticateHost(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	anchors := map[string]string{"first": joinedRelayOld, "second": otherPrior}
	for name, thread := range anchors {
		if _, err := eng.Do(joinedCtx, &core.Op{
			Kind: core.OpRegister, Name: name, SessionID: thread,
			Agent: &core.AgentInfo{HostID: joinedClaudeHost, Harness: "Claude Code", Surface: harnessenv.ClaudeDesktop},
		}); err != nil {
			t.Fatal(err)
		}
	}
	writeJoinedClaudeEvidence(t, true)
	writeJoinedClaudeAppRecord(t, joinedClaudeLive, joinedClaudeRelay, []string{joinedRelayOld, otherPrior})
	for _, thread := range anchors {
		if observed := observeHostClaude(thread); observed.App != joinedClaudeLive || observed.Process.PID != os.Getpid() {
			t.Fatalf("setup: no verified process for the known app lineage: %+v", observed)
		}
	}
	reports := make(chan engine.WakeResult, 8)
	hub := joinedCodexWakeHub(eng, reports)
	defer func() {
		cancel()
		hub.Close()
	}()
	b := newWakeBridge(hub.URL, secret, joinedClaudeHost, nil)
	b.client, b.streams = hub.Client(), hub.Client()
	b.claudeObservation = true
	bridgeRun := startJoinedWakeBridge(t, ctx, b)
	waitJoinedBridge(t, ctx, eng, bridgeRun)
	for range anchors {
		select {
		case report := <-reports:
			if report.ClaudeHost == nil || report.ClaudeHost.App != joinedClaudeLive {
				t.Fatalf("setup: no destination app observation: %+v / %+v", report, report.ClaudeHost)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("setup: joined bridge did not observe both current rows")
		}
	}
	board, err := eng.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, row := range board["agents"].([]map[string]any) {
		if thread, ok := anchors[row["id"].(string)]; ok {
			seen++
			if session := row["sessions"].(map[string]any)["current"]; session != thread {
				t.Fatalf("ambiguous app lineage replaced %s's seat %s with %v", row["id"], thread, session)
			}
		}
	}
	if seen != len(anchors) {
		t.Fatalf("missing fixture seats: %v", board["agents"])
	}
	for name, thread := range anchors {
		view, err := eng.DiagnoseWake(ctx, observer["token"].(string), name)
		if err != nil || view["thread"] != thread ||
			view["claude_rebind_refusal"] != "Another seat matches the app lineage or holds the destination CLI session." {
			t.Errorf("expected diagnosis of the refused rebind for %s with its original thread: %v / %v", name, view, err)
		}
	}
}

func runJoinedClaudeDesktop(t *testing.T, mode string) {
	optIn := mode == "relay" || mode == "rebind"
	lateSeat := mode == "late-cold-seat"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	eng := archivedCodexWakeEngine(t, "unrelated-host")
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	credential, err := eng.HostCredentialByHuman(ctx, "add", joinedClaudeHost, "Joined desktop fixture")
	if err != nil {
		t.Fatal(err)
	}
	secret := credential["credential"].(string)
	joinedCtx, release, err := eng.AuthenticateHost(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	invoke := func(ctx context.Context, op *core.Op) core.Result {
		t.Helper()
		r, err := eng.Do(ctx, op)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	sender := invoke(ctx, &core.Op{Kind: core.OpRegister, Name: "sender"})["token"].(string)
	register := func(name, thread string, relay bool) string {
		info := &core.AgentInfo{HostID: joinedClaudeHost, Harness: "Claude Code", Surface: harnessenv.ClaudeDesktop}
		if relay {
			info.ClaudeRelay = core.ClaudeRelayEnabled
		}
		return invoke(joinedCtx, &core.Op{
			Kind: core.OpRegister, Agent: info, Name: name, SessionID: thread,
		})["token"].(string)
	}
	register("a-target", joinedClaudeTarget, false)
	relayThread := joinedClaudeRelay
	if mode == "rebind" {
		relayThread = joinedRelayOld
	}
	var relay string
	if lateSeat {
		register("b-late", joinedClaudeRelay, false)
		invoke(ctx, &core.Op{Kind: core.OpSweep, DeadAgents: []string{"b-late"}})
	} else {
		relay = register("relay", relayThread, optIn)
	}
	feed, unrelay, relayAttachErr := eng.AttachHumanRelay()
	if relayAttachErr != nil {
		t.Fatal(relayAttachErr)
	}
	defer unrelay()
	hub := joinedCodexWakeHub(eng, make(chan engine.WakeResult, 32))
	defer func() {
		cancel()
		hub.Close()
	}()

	var lines <-chan string
	if optIn {
		lines = attachJoinedClaudeSelfWake(t, ctx, eng, "relay", relay, hub, secret, mode == "rebind")
	}
	writeJoinedClaudeEvidence(t, optIn)
	if lateSeat {
		writeJoinedClaudeAppRecord(t, joinedClaudeLate, joinedClaudeRelay, nil)
		if observation := observeHostClaude(joinedClaudeRelay); !observation.Cold {
			t.Fatalf("setup: late seat not cold: %+v", observation)
		}
	}
	if observation := observeHostClaude(joinedClaudeTarget); !observation.Cold {
		t.Fatalf("setup: target not cold: %+v", observation)
	}
	if optIn {
		if observation := observeHostClaude(relayThread); observation.Process.PID != os.Getpid() {
			t.Fatalf("setup: no live fixture lineage: %+v", observation)
		}
	}
	b := newWakeBridge(hub.URL, secret, joinedClaudeHost, nil)
	b.streams, b.client = hub.Client(), hub.Client()
	b.claudeObservation = true
	ready := make(chan struct{})
	lateReady := make(chan struct{})
	b.observeClaude = func(thread string) engine.ClaudeHostObservation {
		if lateSeat && thread == joinedClaudeRelay {
			select {
			case <-lateReady:
			case <-ctx.Done():
				return engine.ClaudeHostObservation{}
			}
		}
		select {
		case <-ready:
			return observeHostClaude(thread)
		case <-ctx.Done():
			return engine.ClaudeHostObservation{}
		}
	}
	bridgeRun := startJoinedWakeBridge(t, ctx, b)
	waitJoinedBridge(t, ctx, eng, bridgeRun)
	invoke(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender, To: "a-target", MsgType: core.MsgQuestion,
		Body: "private ask only for the intended target",
	})
	close(ready)
	if mode == "rebind" {
		for {
			if own, session := eng.SelfWaking("relay"); own && session == joinedClaudeRelay {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal("joined Claude rebind did not activate its pending socket claim")
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	if !optIn {
		select {
		case n := <-feed:
			if !strings.Contains(n.Body, "1 Claude Desktop seats cold") ||
				!strings.Contains(n.Body, "claude://code/continue?session="+joinedClaudeCold) ||
				strings.Contains(n.Body, "private ask") {
				t.Fatalf("wanted grouped cold contact with the destination app link, got %+v", n)
			}
		case <-ctx.Done():
			t.Fatal("joined Claude Desktop cold contact never reached the human relay")
		}
		assertJoinedClaudeRelayCoverage(t, ctx, eng, false)
		if lateSeat {
			serial := invoke(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: "b-late", MsgType: core.MsgRequest,
				Body: "private ask for the late seat", RequestPriority: "high",
			})["msg_serial"].(uint64)
			close(lateReady)
			select {
			case n := <-feed:
				if n.Contact == nil || n.Contact.Message != serial || n.Contact.Recipient != "b-late" ||
					n.Contact.OpenHost != joinedClaudeHost || n.Contact.OpenURL != "claude://code/continue?session="+joinedClaudeLate || n.Body != "" {
					t.Fatalf("late joined seat must get its own contact with the destination link: %+v contact=%+v", n, n.Contact)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("late joined seat got no individual contact after the initial grouped notice")
			}
		} else {
			receipt := invoke(ctx, &core.Op{
				Kind: core.OpSendMessage, Token: sender, To: "a-target", MsgType: core.MsgRequest,
				Body: "ask after the destination confirmed the seat is cold",
			})
			delivery, _ := receipt["delivery"].(core.Result)
			note, _ := receipt["note"].(string)
			if receipt["ok"] != true || delivery["session"] != joinedClaudeCold || delivery["relay"] != nil ||
				!strings.Contains(note, "update(claude_relay:true)") {
				t.Fatalf("wanted the opt-in remedy in the joined cold-send receipt: %v", receipt)
			}
		}
		return
	}
	got := collect(lines, 2, 4*time.Second)
	if len(got) != 2 || !strings.Contains(got[0], "joined-fixture-token") ||
		!strings.Contains(got[1], "new question from sender") ||
		strings.Contains(got[1], "private ask") {
		board, _ := eng.Board(ctx)
		t.Fatalf("joined Claude session did not receive its own factual relay wake: %v board=%v", got, board["agents"])
	}
	assertJoinedClaudeRelayCoverage(t, ctx, eng, true)
	mail, err := eng.Inbox(engine.WithHostAgentToken(joinedCtx, relay), relay)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(mail["inbox"])
	if err != nil || !strings.Contains(string(raw), `"claude_relay_session":"`+joinedClaudeCold+`"`) ||
		strings.Contains(string(raw), "private ask") {
		t.Fatalf("wanted the current Claude relay action, got %s / %v", raw, err)
	}
	select {
	case n := <-feed:
		t.Fatalf("the grouped fallback paged the person while a live relay was available: %+v", n)
	case extra := <-lines:
		t.Fatalf("the joined socket was written twice: %s", extra)
	case <-time.After(250 * time.Millisecond):
	}
}

func assertJoinedClaudeRelayCoverage(t *testing.T, ctx context.Context, eng *engine.Engine, available bool) {
	t.Helper()
	board, err := eng.Board(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := board["agents"].([]map[string]any)
	for _, row := range rows {
		if row["id"] != "a-target" {
			continue
		}
		view, _ := row["joined_wake"].(core.Result)
		if view["claude_observation"] != "cold" || view["claude_relay_ready"] != false ||
			view["claude_relay_available"] != available {
			t.Fatalf("cold target's own readiness and relay availability are different: %v", view)
		}
		return
	}
	t.Fatal("joined cold target is absent from the board")
}

func writeJoinedClaudeEvidence(t *testing.T, live bool) {
	t.Helper()
	writeJoinedClaudeAppRecord(t, joinedClaudeCold, joinedClaudeTarget, nil)
	if !live {
		return
	}
	writeJoinedClaudeAppRecord(t, joinedClaudeLive, joinedClaudeRelay, []string{joinedRelayOld})
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	start, err := procinfo.Start(pid)
	if err != nil {
		t.Fatal(err)
	}
	sessions := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	writeJoinedClaudeFixture(t, filepath.Join(sessions, strconv.Itoa(pid)+".json"), map[string]any{
		"sessionId": joinedClaudeRelay, "hostSessionId": joinedClaudeLive,
		"entrypoint": "claude-desktop", "procStart": procinfo.Stamp(start), "pid": pid,
	})
}

func writeJoinedClaudeAppRecord(t *testing.T, app, thread string, prior []string) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "Library", "Application Support", "Claude", "claude-code-sessions", "account", "workspace")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeJoinedClaudeFixture(t, filepath.Join(dir, app+".json"), map[string]any{
		"sessionId": app, "cliSessionId": thread, "priorCliSessionIds": prior,
	})
}

func writeJoinedClaudeFixture(t *testing.T, path string, value map[string]any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func attachJoinedClaudeSelfWake(t *testing.T, ctx context.Context, eng *engine.Engine,
	agent, relay string, hub *httptest.Server, secret string, pending ...bool,
) <-chan string {
	t.Helper()
	sock := sockPath(t)
	lines := listenLines(t, sock)
	prev := threadServed()
	noteThread(joinedClaudeRelay)
	t.Cleanup(func() { noteThread(prev) })
	t.Setenv("CLAUDE_CODE_MESSAGING_SOCKET", sock)
	t.Setenv("CLAUDE_CODE_MESSAGING_TOKEN", "joined-fixture-token")
	fixtureSelfWakeIdentity(t, sock)
	var watcher inboxWatcher
	watcher.start(ctx, hub.Client(), hub.URL+"/mcp", secret, relay)
	for {
		if len(pending) > 0 && pending[0] {
			if watcher.sinceOf(relay) != 0 {
				if own, _ := eng.SelfWaking(agent); own {
					t.Fatal("a not-yet-current joined stream suppressed the daemon before rebind")
				}
				return lines
			}
		}
		if own, session := eng.SelfWaking(agent); own && session == joinedClaudeRelay {
			return lines
		}
		select {
		case <-ctx.Done():
			t.Fatal("joined Claude stdio bridge never attached with its real socket claim")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func startJoinedWakeBridge(
	t *testing.T, ctx context.Context, b *wakeBridge, stages ...*engine.RequestStageTrace,
) *joinedBridgeAttempt {
	t.Helper()
	stage := &engine.RequestStageTrace{}
	if len(stages) != 0 {
		stage = stages[0]
	}
	a := newJoinedBridgeAttempt(ctx, b, stage)
	t.Cleanup(func() {
		a.stop()
		<-a.done
		t.Logf("joined bridge final: %s", a.diagnostic())
		if a.err != nil && !errors.Is(a.err, context.Canceled) {
			t.Errorf("joined host bridge: %v; %s", a.err, a.diagnostic())
		}
	})
	return a
}

func waitJoinedBridge(t *testing.T, ctx context.Context, eng *engine.Engine, a *joinedBridgeAttempt) {
	t.Helper()
	if err := awaitJoinedBridge(ctx, eng, a); err != nil {
		// Only on failure: distinguish a client/network wait from a server
		// or engine mutex wait without guessing from a silent 15s deadline.
		stacks := make([]byte, 1<<20)
		n := runtime.Stack(stacks, true)
		t.Fatalf("%v\njoined bridge fixture goroutines:\n%s", err, stacks[:n])
	}
	t.Logf("joined bridge visible in engine: %s", a.diagnostic())
}

func TestJoinedClaudeCodeKeepsItsOwnSocketWriter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the Claude session fixture uses a Unix socket")
	}
	eng := archivedCodexWakeEngine(t, "unrelated-host")
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	grant, err := eng.HostCredentialByHuman(ctx, "add", joinedClaudeHost, "Joined Claude Code fixture")
	if err != nil {
		t.Fatal(err)
	}
	secret := grant["credential"].(string)
	joined, release, err := eng.AuthenticateHost(ctx, secret)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	worker, err := eng.Do(joined, &core.Op{
		Kind: core.OpRegister, Name: "worker", SessionID: joinedClaudeRelay,
		Agent: &core.AgentInfo{HostID: joinedClaudeHost, Harness: "Claude Code"},
	})
	if err != nil {
		t.Fatal(err)
	}
	sender, err := eng.Do(ctx, &core.Op{Kind: core.OpRegister, Name: "sender"})
	if err != nil {
		t.Fatal(err)
	}
	hub := joinedCodexWakeHub(eng, make(chan engine.WakeResult, 1))
	defer func() {
		cancel()
		hub.Close()
	}()
	lines := attachJoinedClaudeSelfWake(t, ctx, eng, "worker", worker["token"].(string), hub, secret)
	if _, err := eng.Do(ctx, &core.Op{
		Kind: core.OpSendMessage, Token: sender["token"].(string),
		To: "worker", MsgType: core.MsgQuestion, Body: "joined Claude Code's test question",
	}); err != nil {
		t.Fatal(err)
	}
	got := collect(lines, 2, 3*time.Second)
	if len(got) != 2 || !strings.Contains(got[1], "joined Claude Code's test question") {
		t.Fatalf("joined Claude Code self-wake did not deliver the inbox digest: %v", got)
	}
	if extra := collect(lines, 1, 250*time.Millisecond); len(extra) != 0 {
		t.Fatalf("joined Claude Code socket had a second writer: %v", extra)
	}
}
