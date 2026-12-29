// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/harnessenv"
	"github.com/agenxy/dibs/internal/procinfo"
)

func TestPendingSelfWakeRebindKeepsCredentialAndOwnerFences(t *testing.T) {
	for _, mode := range []string{"current", "released", "cancelled", "rotated", "intervening-session", "new-native-owner"} {
		t.Run(mode, func(t *testing.T) {
			e, ctx, cancel := runningEngine(t)
			defer cancel()
			registered, err := e.Do(ctx, &core.Op{
				Kind: core.OpRegister, Name: "worker", SessionID: restartClaudeOld,
				Agent: &core.AgentInfo{HostID: "test", Harness: "Claude Code"},
			})
			if err != nil {
				t.Fatal(err)
			}
			token := registered["token"].(string)
			process, err := procinfo.Inspect(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			streamCtx, closeStream := context.WithCancel(WithSelfWakePeer(ctx, "first-peer"))
			defer closeStream()
			release, held := e.AttachSelfWakerFor(streamCtx, token, restartClaudeNew, "pending", "")
			defer release()
			if held {
				t.Fatal("not-current stream was admitted before its exact rebind")
			}
			if own, _ := e.SelfWaking("worker"); own {
				t.Fatal("pending claim suppressed the daemon before its exact rebind")
			}
			if _, held := e.SelfWakeStanding(streamCtx, token, restartClaudeNew, "pending", "", true); held {
				t.Fatal("pending stream received mailbox standing before rebind")
			}
			rebind := func(session string) {
				t.Helper()
				res, err := e.query(ctx, func() core.Result {
					return core.Result{"ok": e.saveClaudeBinding(e.state.Agents["worker"], harnessenv.SessionProcess{
						Session: session, PID: process.PID, Start: process.Start.UnixMilli(),
					})}
				})
				if err != nil || res["ok"] != true {
					t.Fatalf("setup: production binding path refused: %v / %v", res, err)
				}
			}
			switch mode {
			case "current":
			case "released":
				release()
			case "cancelled":
				closeStream()
			case "rotated":
				_, err := e.query(ctx, func() core.Result {
					op := &core.Op{
						Kind: core.OpRotateAgentCredentials, To: "worker", Token: token,
						SessionID: restartClaudeOld, NewToken: strings.Repeat("a", 64), MintedNonce: strings.Repeat("b", 64),
					}
					if err := e.state.Admit(op); err != nil {
						t.Error("setup: rotation admission", err)
						return nil
					}
					if _, err := e.applyAndLedger(op, time.Now()); err != nil {
						t.Error("setup: rotation application", err)
					}
					return nil
				})
				if err != nil {
					t.Fatal(err)
				}
			case "intervening-session":
				rebind("288828e4-1111-4222-8333-444455557777")
			case "new-native-owner":
				native := WithNativeSocketBridge(ctx, NativeSocketBridge{Session: restartClaudeNew, Process: "second-peer"})
				confirmed, err := e.ConfirmNativeMailbox(native, token, restartClaudeOld)
				if err != nil || confirmed["ok"] != true {
					t.Fatal("setup: native owner confirmation failed", confirmed, err)
				}
				newRelease, held := e.AttachSelfWakerFor(native, token, restartClaudeNew, "new-owner", restartClaudeOld)
				defer newRelease()
				if !held {
					t.Fatal("setup: newer native owner was not admitted")
				}
			}
			rebind(restartClaudeNew)
			_, held = e.SelfWakeStanding(streamCtx, token, restartClaudeNew, "pending", "", true)
			if held != (mode == "current") {
				t.Fatalf("pending claim did not respect %s at rebind: held=%t", mode, held)
			}
			if own, _ := e.SelfWaking("worker"); own != (mode == "current") {
				t.Fatalf("pending claim changed suppression despite %s: held=%t", mode, own)
			}
			if mode == "current" {
				if _, wrongPeer := e.SelfWakeStanding(WithSelfWakePeer(ctx, "different-peer"), token,
					restartClaudeNew, "pending", "", true); wrongPeer {
					t.Fatal("rebind transferred the retained stream's claim to another peer")
				}
			}
		})
	}
}
