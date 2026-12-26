// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/humanask"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/testcodexipc"
	"github.com/agenxy/dibs/internal/wakeexec"
)

func TestWake835ActualJoinedFailedColdOpen(t *testing.T) {
	verifyJoinedColdOpen(t, false)
}

func TestWake835ActualJoinedColdOpenWaitsForOpenTool(t *testing.T) {
	verifyJoinedColdOpen(t, true)
}

func verifyJoinedColdOpen(t *testing.T, busy bool) {
	t.Helper()
	setupJoinedWakeRestart(t)
	t.Setenv("DIBS_DIR", cliIPCProfile(t)) // each case owns its app-open attempt memo
	binary := filepath.Join(t.TempDir(), "codex")
	buildCLIFixture(t, binary, "../../internal/wakeexec/testdata/codexqueue")
	f := hostHumanRecoveryDaemon(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	const host = "joined-cold-open"
	client := wake835Joined(f, f.admin(t, "add", host))
	app := testcodexipc.Start(t, "no-owner", nil)
	sender := f.tool(t, "register", map[string]any{"name": "cold-open-sender", "nonce": "cold-open-sender"})["token"]
	worker := wake835Register(t, f, client, "cold-open-worker", "Codex", harnessenv.ChatGPTApp, testcodexipc.Thread, nil)
	wake835Call(t, f, client, "hook_poll", map[string]any{"session_id": testcodexipc.Thread, "event": "Stop"},
		map[string]any{"com.dibs/token": worker["token"]})
	b := wake835HostBridge(t, f, client, host, map[string]boardconfig.WakeExec{
		"codex": {Argv: []string{binary, "queue", "--thread", "{thread}", "--message", "{message}"}},
	})
	b.run = nil // run the real queue adapter against the fixture executable
	var started time.Time
	prepareOpenTool := func() {}
	if busy {
		started = time.Now().UTC().Add(-23 * time.Hour)
		prepareOpenTool = func() {
			// The queue and open ran before the host could see the rollout.
			// Its next read sees the old call and a still-current app.
			record := joinedCodexRollout(t, testcodexipc.Thread)
			record("event_msg", started, map[string]any{"type": "task_started", "turn_id": "long-fixture-turn"})
			record("response_item", started.Add(time.Minute), map[string]any{
				"type": "function_call", "call_id": "fixture-call", "name": "fixture", "arguments": "PRIVATE-OPEN-CALL",
			})
		}
		b.codexAppLifetime = func() harnessenv.WakeAppLifetime {
			return harnessenv.WakeAppLifetime{Known: true, StartedAt: started.Add(-time.Hour), ObservedAt: time.Now()}
		}
	}
	open := make(chan string, 1)
	finishOpen := make(chan struct{})
	releaseOpen := sync.OnceFunc(func() { close(finishOpen) })
	defer releaseOpen()
	b.show = harnessenv.Shower{
		Holds: func(string) bool { return false },
		Open: func(argv []string) error {
			prepareOpenTool()
			open <- strings.Join(argv, " ")
			select {
			case <-finishOpen:
			case <-ctx.Done():
			}
			return errors.New("PRIVATE-FIXTURE-OPEN-ERROR")
		},
	}
	wake835Start(t, ctx, b, client)
	wake835Mail(t, f, sender, worker["agent_id"], "private joined cold-open mail")
	select {
	case argv := <-open:
		if !strings.Contains(argv, testcodexipc.Thread) || len(app.Inputs()) != 0 {
			t.Fatalf("setup: cold open targeted the wrong thread or sent native input: %s", argv)
		}
	case <-ctx.Done():
		t.Fatal("setup: queued fallback did not attempt the original thread's app open")
	}

	// A command may finish at the end of its delivery budget. The hub must
	// already have the queue admission while the app-open callback is blocked.
	accepted := wake835Report(t, ctx, client, func(r wake835Receipt) bool {
		return r.status == 200 && r.result.OK && r.result.NativeDelivery != ""
	})
	if accepted.result.NativeDelivery == "accepted" || accepted.result.NativeDelivery == "steered" {
		t.Fatalf("the cold wake was reported as native input: %+v", accepted.result)
	}
	releaseOpen()
	opened := wake835Report(t, ctx, client, func(r wake835Receipt) bool {
		return r.result.QueueOpenResult != ""
	})
	if opened.status != 200 || opened.result.QueueOpenResult != "failed" || opened.result.ID != accepted.result.ID {
		t.Fatalf("the open result did not match the previously acknowledged queue admission: %+v", opened)
	}
	receipt := wake835Report(t, ctx, client, func(r wake835Receipt) bool {
		return r.result.CodexObservation != nil && r.result.CodexObservation.Contact != nil
	})
	if !busy && receipt.result.CodexObservation.Contact.Queue != wakeexec.QueueContactReady {
		t.Fatalf("the issuing host did not find the exact retained input and a quiet thread: %+v", receipt.result.CodexObservation.Contact)
	}
	if busy {
		observation := receipt.result.CodexObservation.Contact
		raw, _ := json.Marshal(receipt.result.CodexObservation)
		if receipt.status != 200 || !observation.StartedAt.Equal(started) || strings.Contains(string(raw), "PRIVATE-OPEN-CALL") {
			t.Fatalf("the old open tool did not produce a private, host-scoped activity receipt: %s", raw)
		}
	}
	for {
		view := f.tool(t, "inbox", map[string]any{"token": sender})
		raw, _ := json.Marshal(view)
		if busy && strings.Contains(string(raw), "queued behind a running turn") {
			break
		}
		if strings.Contains(string(raw), "the queued input's app open failed") {
			if busy {
				t.Fatalf("the ongoing tool call was escalated as a failed open: %s", raw)
			}
			if !strings.Contains(string(raw), "on Recovery fixture at codex://threads/"+testcodexipc.Thread) || strings.Contains(string(raw), "PRIVATE-FIXTURE-OPEN-ERROR") {
				t.Fatalf("open failure lost destination provenance or disclosed OS error text: %s", raw)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("open failed on the joined host, but the sender received no contact: %s", raw)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// The real join listener carries both the host's cold-seat evidence and
// the resulting contact to its enrolled human presenter.
func TestWake835ActualJoinedClaudeColdContact(t *testing.T) {
	setupJoinedWakeRestart(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(os.Getenv("HOME"), ".claude"))
	f := hostHumanRecoveryDaemon(t)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	const host = "joined-cold-claude"
	t.Setenv("DIBS_HOST_ID", host)
	hostIDOnce, hostIDValue = sync.Once{}, ""
	t.Cleanup(func() { hostIDOnce, hostIDValue = sync.Once{}, "" })
	client := wake835Joined(f, f.admin(t, "add", host))
	worker := wake835Register(t, f, client, "cold-claude", "Claude Code", harnessenv.ClaudeDesktop, joinedClaudeTarget, nil)
	sender := f.tool(t, "register", map[string]any{"name": "cold-claude-sender", "nonce": "cold-claude-sender"})["token"]
	writeJoinedClaudeEvidence(t, false)
	b := wake835HostBridge(t, f, client, host, nil)
	b.claudeObservation = true
	presented := make(chan humanask.Message, 4)
	key := deviceKey{file: filepath.Join(t.TempDir(), "presenter.key")}
	b.humanUI = &bridgeHumanUI{
		available: func(context.Context) bool { return true },
		key:       func() (signer, error) { return key, nil },
		ask: func(m humanask.Message) (humanask.Answer, error) {
			if m.Contact != nil || strings.Contains(m.Body, "Claude Desktop seats cold since") {
				presented <- m
				m.Receipt("posted")
			}
			return humanask.Answer{}, nil
		},
	}
	wake835Start(t, ctx, b, client)
	wake835Mail(t, f, sender, worker["agent_id"], "PRIVATE-COLD-CLAUDE-MAIL")
	group := waitRelayFixture(t, ctx, presented, "grouped cold Claude contact")
	if !strings.Contains(group.Body, joinedClaudeCold) || !strings.Contains(group.Body, "Recovery fixture") ||
		strings.Contains(group.Body, "PRIVATE-COLD-CLAUDE-MAIL") {
		t.Fatalf("grouped cold contact lost the host/link or disclosed mail: %s", group.Body)
	}

	const lateThread = "a3c43ce2-c1a9-4c5a-9cc8-0ee03cc28571"
	writeJoinedClaudeAppRecord(t, joinedClaudeLate, lateThread, nil)
	late := wake835Register(t, f, client, "late-cold-claude", "Claude Code", harnessenv.ClaudeDesktop, lateThread, nil)
	wake835Call(t, f, client, "hook_poll", map[string]any{"session_id": lateThread, "event": "Stop"},
		map[string]any{"com.dibs/token": late["token"]})
	f.tool(t, "send", map[string]any{
		"token": sender, "to": late["agent_id"], "type": "request",
		"priority": "high", "body": "PRIVATE-LATE-CLAUDE-MAIL",
	})
	for {
		m := waitRelayFixture(t, ctx, presented, "joined late cold Claude contact")
		if m.Contact == nil {
			continue
		}
		if m.Contact.OpenHost != host || !strings.Contains(m.Contact.OpenURL, joinedClaudeLate) ||
			strings.Contains(m.Body, "PRIVATE-LATE-CLAUDE-MAIL") {
			t.Fatalf("joined contact lost destination authorization or exposed mail: %+v", m)
		}
		break
	}
}

// The fixture seeds the historical observation, which is produced through
// native local ancestry in TestHeadlessBridgeRegistrationNamesItsHostingAgent.
// Replayed contacts enter here through real joined TLS and its MCP mailbox.
func TestWake835ActualJoinKeepsRecordedHostedContactOnHost(t *testing.T) {
	setupJoinedWakeRestart(t)
	const original = "original-workstation"
	const foreign = "different-workstation"
	const parentToken = "recorded-fixture-parent-token"
	f := hostHumanRecoveryDaemon(t, func(dir string) {
		seedJoinedHostedContacts(t, dir, original, foreign, parentToken)
	})
	client := wake835Joined(f, f.admin(t, "add", original))
	f.admin(t, "add", foreign)
	sender := f.tool(t, "register", map[string]any{"name": "hosted-sender", "nonce": "hosted-sender"})["token"]
	for _, worker := range []string{"hosted-same", "hosted-foreign"} {
		result := f.tool(t, "send", map[string]any{"token": sender, "to": worker, "type": "request", "body": "PRIVATE-HOSTED-MAIL"})
		note, _ := result["note"].(string)
		underParent := strings.Contains(note, "headlessly under recorded-parent")
		if underParent != (worker == "hosted-same") {
			t.Fatalf("hosted contact selected the wrong parent for %s: %v", worker, result)
		}
	}
	deadline := time.After(5 * time.Second)
	for {
		view := wake835Call(t, f, client, "check_in", map[string]any{"token": parentToken}, nil)
		raw, _ := json.Marshal(view["agent_updates"])
		if strings.Contains(string(raw), "hosted-same") {
			if strings.Contains(string(raw), "hosted-foreign") || strings.Contains(string(raw), "PRIVATE-HOSTED-MAIL") {
				t.Fatalf("wrong hosted contact or leaked mail: %s", raw)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("recorded parent never received the same-host contact")
		case <-time.After(350 * time.Millisecond):
		}
	}
}

func seedJoinedHostedContacts(t *testing.T, dir, original, foreign, parentToken string) {
	t.Helper()
	const node = "3f852a06"
	if err := os.WriteFile(filepath.Join(dir, "node_id"), []byte(node), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := ledger.LoadOrCreateKey(filepath.Join(dir, "key"))
	if err != nil {
		t.Fatal(err)
	}
	led, err := ledger.Open(filepath.Join(dir, "ledger.jsonl"), node, key)
	if err != nil {
		t.Fatal(err)
	}
	state := core.NewState(node, core.DefaultLimits())
	at := time.Now()
	ops := []core.Op{
		{
			Kind: core.OpRegister, Name: "recorded-parent", NewToken: parentToken,
			Agent: &core.AgentInfo{HostID: original, Harness: "Claude Code", Surface: harnessenv.ClaudeDesktop},
		},
		{
			Kind: core.OpRegister, Name: "hosted-same", NewToken: "fixture-same-token",
			Agent: &core.AgentInfo{HostID: original, Surface: harnessenv.Headless, HostedBy: "recorded-parent", HostedByCreated: 1},
		},
		{
			Kind: core.OpRegister, Name: "hosted-foreign", NewToken: "fixture-foreign-token",
			Agent: &core.AgentInfo{HostID: foreign, Surface: harnessenv.Headless, HostedBy: "recorded-parent", HostedByCreated: 1},
		},
	}
	for _, op := range ops {
		if _, _, err := state.Apply(&op, at); err != nil {
			t.Fatal(err)
		}
		if err := led.Append(state.Serial, at, &op); err != nil {
			t.Fatal(err)
		}
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	if err := boardbackup.RecordServingBuild(dir, seededJoinFixtureVersion); err != nil {
		t.Fatal(err)
	}
}
