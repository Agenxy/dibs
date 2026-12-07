// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/procinfo"
)

const (
	restartClaudeOld = "6336088d-1111-4222-8333-444455556666"
	restartClaudeApp = "local_08697f65-6786-4c61-96f8-9af1aa07b24e"
	restartClaudeNew = "288828e4-1111-4222-8333-444455556666"
)

func TestClaudeDesktopRestartKeepsTheOriginalMailbox(t *testing.T) {
	for _, via := range []string{"SessionStart", "sidecar on send"} {
		t.Run(via, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testClaudeDesktopRestart(t, via) })
		})
	}
}

func testClaudeDesktopRestart(t *testing.T, via string) {
	t.Helper()
	process, err := procinfo.Inspect(os.Getpid())
	if err != nil {
		t.Skipf("fixture requires a kernel process start stamp: %v", err)
	}
	f := newReopenContactFixture(t)
	if via == "SessionStart" {
		f.do(t, &core.Op{
			Kind: core.OpSendMessage, Token: f.sender, To: "lead", MsgType: core.MsgRequest,
			Body: "mail sent while the old process is closed",
		})
		synctest.Sleep(time.Second)
		synctest.Wait()
		old, err := f.e.query(f.ctx, func() core.Result {
			_, closed := f.e.closedClaudeBinding(f.e.state.Agents["lead"])
			return core.Result{"closed": closed}
		})
		if err != nil || old["closed"] != true {
			t.Fatalf("setup: old session did not have a closed route: %v / %v", old, err)
		}
	}
	writeRestartedClaudeSidecar(t, restartClaudeApp, restartClaudeNew, process)
	const message = "mail for the original desktop conversation"
	sent := f.do(t, &core.Op{
		Kind: core.OpSendMessage, Token: f.sender, To: "lead", MsgType: core.MsgRequest,
		Body: message, RequestPriority: "high",
	})
	serial := sent["msg_serial"].(uint64)
	if via == "SessionStart" {
		out, err := f.e.HookPollFrom(f.ctx, restartClaudeNew, "SessionStart", "", f.e.HostID(), false, false)
		hook, _ := out["hookSpecificOutput"].(map[string]any)
		context, _ := hook["additionalContext"].(string)
		if err != nil || !strings.Contains(context, message) {
			t.Errorf("replacement SessionStart did not find the original mailbox: %v / %v", out, err)
		}
	}
	synctest.Sleep(time.Second)
	synctest.Wait()
	got, err := f.e.query(f.ctx, func() core.Result {
		l := f.e.state.Agents["lead"]
		m := f.e.state.Messages[serial]
		_, closed := f.e.closedClaudeBinding(l)
		return core.Result{
			"session": l.CurrentSession, "closed": closed, "created": l.CreatedSerial, "contact": m.ContactEscalatedAt,
		}
	})
	if err != nil || got["session"] != restartClaudeNew || got["created"] != f.created {
		t.Errorf("desktop restart did not rebind the original identity: %v / %v", got, err)
	}
	if got["closed"] != false || got["contact"] != uint64(0) {
		t.Errorf("a live Desktop session was diagnosed as closed or paged the person: %v", got)
	}
	rebinds := 0
	for _, op := range f.ledger.ops {
		if op.Kind == core.OpRefreshSessionProcess && op.SessionID == restartClaudeNew {
			rebinds++
		}
	}
	if rebinds != 1 {
		t.Errorf("expected one durable rebind, got %d", rebinds)
	}
	replayed := core.NewState("reopen-contact", core.DefaultLimits())
	for _, op := range f.ledger.ops {
		if _, _, err := replayed.Apply(op, time.Now()); err != nil {
			t.Fatalf("replay of %s: %v", op.Kind, err)
		}
	}
	if l := replayed.Agents["lead"]; l.CurrentSession != restartClaudeNew || l.CreatedSerial != f.created {
		t.Errorf("replay lost the same-seat rebind: session=%s created=%d", l.CurrentSession, l.CreatedSerial)
	}
	select {
	case argv := <-f.opened:
		t.Errorf("a Desktop rebind opened the app: %q", argv)
	default:
	}
}

func writeRestartedClaudeSidecar(t *testing.T, app, cli string, process procinfo.Process) {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".claude", "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(map[string]any{
		"pid": process.PID, "sessionId": cli, "hostSessionId": app,
		"entrypoint": "claude-desktop", "procStart": procinfo.Stamp(process.Start),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(process.PID)+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeDesktopRestartRefusesAConflictingIdentity(t *testing.T) {
	for _, mode := range []string{"other host", "new CLI already owned", "different app"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				process, err := procinfo.Inspect(os.Getpid())
				if err != nil {
					t.Skipf("fixture requires a kernel start stamp: %v", err)
				}
				f := newReopenContactFixture(t)
				app, host := restartClaudeApp, f.e.HostID()
				switch mode {
				case "other host":
					host = "fixture-other-host"
				case "new CLI already owned":
					f.do(t, &core.Op{Kind: core.OpRegister, Name: "other", SessionID: restartClaudeNew})
				case "different app":
					app = "local_fixture-other-app"
				}
				writeRestartedClaudeSidecar(t, app, restartClaudeNew, process)
				if _, err := f.e.HookPollFrom(f.ctx, restartClaudeNew, "SessionStart", "", host, false, false); err != nil {
					t.Fatal(err)
				}
				got, err := f.e.query(f.ctx, func() core.Result {
					return core.Result{"session": f.e.state.Agents["lead"].CurrentSession}
				})
				if err != nil || got["session"] != restartClaudeOld {
					t.Fatalf("conflicting evidence moved the mailbox: %v / %v", got, err)
				}
			})
		})
	}
}

func TestClaudeDesktopSidecarDoesNotUndoNonceRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		process, err := procinfo.Inspect(os.Getpid())
		if err != nil {
			t.Skipf("fixture requires a kernel start stamp: %v", err)
		}
		f := newReopenContactFixture(t)
		const moved = "host-67330"
		f.do(t, &core.Op{
			Kind: core.OpResume, Nonce: "reopen-contact-lead", ResumeID: "fixture-activation",
			SessionAlias: moved,
		})
		// The previous app conversation restarts while the recovered agent
		// is in its new activation and has unread mail.
		writeRestartedClaudeSidecar(t, restartClaudeApp, restartClaudeNew, process)
		const body = "mail for the recovered activation"
		f.do(t, &core.Op{
			Kind: core.OpSendMessage, Token: f.sender, To: "lead", MsgType: core.MsgRequest, Body: body,
		})
		out, err := f.e.HookPollFrom(f.ctx, restartClaudeNew, "SessionStart", "", f.e.HostID(), false, false)
		if err != nil {
			t.Fatal(err)
		}
		hook, _ := out["hookSpecificOutput"].(map[string]any)
		content, _ := hook["additionalContext"].(string)
		if strings.Contains(content, body) {
			t.Fatal("the previous app conversation received mail for the recovered agent")
		}
		synctest.Sleep(time.Second)
		synctest.Wait()
		got, err := f.e.query(f.ctx, func() core.Result {
			row := f.e.state.Agents["lead"]
			return core.Result{"session": row.CurrentSession, "primary": row.SessionID}
		})
		if err != nil || got["session"] != moved || got["primary"] != restartClaudeOld {
			t.Fatalf("the old sidecar changed the explicit recovery: %v / %v", got, err)
		}
	})
}
