// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestReplacementHookProcess(t *testing.T) {
	if os.Getenv("DIBS_TEST_REPLACEMENT_HOOK") != "1" {
		return
	}
	if err := hookPoll([]string{"--claude-plugin"}); err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}

// The command is the installed SessionStart entry, invoked by the same native
// parent as the managed stdio bridge. No test sets a native binding or a hook
// token. Stop must enter through the same production door, not a setter that
// the installed hook never calls.
func replacementFixtureHook(t *testing.T, f *recoveryStdio, session, event string, prompt ...string) map[string]any {
	t.Helper()
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestReplacementHookProcess$")
	cmd.Env = []string{
		"DIBS_TEST_REPLACEMENT_HOOK=1", "HOME=" + f.dir, "USERPROFILE=" + f.dir,
		"DIBS_DIR=" + f.dir, "DIBS_ADDR=" + strings.TrimPrefix(f.srv.URL, "http://"),
		"DIBS_HOST_ID=recovery-host", "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
		"TMPDIR=" + os.TempDir(), "TEMP=" + os.TempDir(),
	}
	input := map[string]any{
		"session_id": session, "hook_event_name": event, "stop_hook_active": true,
	}
	if len(prompt) != 0 {
		input["prompt"] = prompt[0]
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = strings.NewReader(string(body))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("setup: real native lifecycle hook failed: %v", err)
	}
	var result map[string]any
	if len(out) == 0 {
		return map[string]any{}
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("setup: hook did not return one JSON object: %v", err)
	}
	if len(out) > 16*1024 {
		t.Fatal("combined native hook exceeded the shared 16 KiB limit")
	}
	return result
}

func TestReplacementMailboxHookAfterSocketSurrender(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		t.Run(event, func(t *testing.T) {
			f, _ := nativeMailboxFixture(t, true)
			refuseFixtureMailbox(t, f)
			primary := custodyFixtureCall(t, f, "register", map[string]any{
				"name": "former-primary", "nonce": "synthetic-former-primary", "kind": "persistent",
			})
			extra := custodyFixtureCall(t, f, "register", map[string]any{
				"name": "foreign-extra", "nonce": "synthetic-foreign-extra", "kind": "persistent",
			})
			heir := custodyFixtureCall(t, f, "register", map[string]any{"name": "saved-replacement", "kind": "persistent"})
			primaryID, pOK := primary["agent_id"].(string)
			extraID, xOK := extra["agent_id"].(string)
			heirID, hOK := heir["agent_id"].(string)
			if !pOK || !xOK || !hOK || primaryID == heirID || extraID == heirID || heir["credential_mode"] != "bridge" {
				t.Fatal("setup: three separate native mailboxes were not created")
			}
			if saved := savedRecoveryCredential(t, f, "saved-replacement"); saved.Agent != heirID || saved.Token == "" {
				t.Fatal("setup: replacement is not the current saved custody")
			}
			waitRecoverySelfWake(t, f, primaryID)
			waitRecoverySelfWake(t, f, heirID)
			// Unlink only this fixture's socket, leaving an ordinary file at
			// the same path. The real bridge hits ENOTSOCK and surrenders.
			if err := os.Remove(f.wakeSocket); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(f.wakeSocket, []byte("not a socket"), 0o600); err != nil {
				t.Fatal(err)
			}
			sender := f.direct(t, "register", map[string]any{"name": "hook-sender", "nonce": "synthetic-hook-sender"})
			if sender["token"] == nil {
				t.Fatal("setup: no sender")
			}
			mail := secondaryMailboxSend(t, f, sender["token"], heirID, "replacement-hook-marker")
			deadline := time.Now().Add(5 * time.Second)
			for {
				live, _ := f.eng.SelfWaking(heirID)
				if !live {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("setup: failed socket write did not surrender the bridge claim")
				}
				time.Sleep(10 * time.Millisecond)
			}
			secondaryMailboxSend(t, f, sender["token"], extraID, "foreign-extra-marker")
			body := string(marshalFixtureResult(t, replacementFixtureHook(t, f, recoveryFixtureThread, event)))
			if !strings.Contains(body, fmt.Sprintf("#%.0f", mail["msg_serial"])) {
				t.Fatal("hook omitted current replacement after socket surrender")
			}
			if strings.Contains(body, "foreign-extra-marker") {
				t.Fatal("hook disclosed a foreign extra mailbox sharing the physical session")
			}
			if again := replacementFixtureHook(t, f, recoveryFixtureThread, "Stop"); len(again) != 0 {
				t.Fatalf("following Stop repeated a seen-once item: %v", again)
			}
			f.restartBoard()
			if again := replacementFixtureHook(t, f, recoveryFixtureThread, "Stop"); len(again) != 0 {
				t.Fatal("daemon restart forgot the replacement mailbox's seen-once credit")
			}
			secondaryMailboxSend(t, f, sender["token"], heirID, "replacement-after-restart")
			after := string(marshalFixtureResult(t, replacementFixtureHook(t, f, recoveryFixtureThread, "Stop")))
			if !strings.Contains(after, "replacement-after-restart") || strings.Contains(after, "foreign-extra-marker") {
				t.Fatal("hook did not retain authenticated mailbox isolation after daemon restart")
			}
			all, err := f.eng.AllMessages(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, item := range all["messages"].([]*core.Message) {
				if item.Serial == uint64(mail["msg_serial"].(float64)) {
					found = true
					if item.To != heirID {
						t.Fatal("replacement presentation was credited to another mailbox")
					}
				}
			}
			if !found {
				t.Fatal("fixture lost retained replacement mail")
			}
		})
	}
}

func TestReplacementHookUnverifiedCallerDoesNotReadCustody(t *testing.T) {
	f, _ := nativeMailboxFixture(t, false)
	refuseFixtureMailbox(t, f)
	primary := custodyFixtureCall(t, f, "register", map[string]any{"name": "outsider-primary", "nonce": "synthetic-outsider-primary"})
	first := custodyFixtureCall(t, f, "register", map[string]any{"name": "saved-hook-seat"})
	sender := f.direct(t, "register", map[string]any{"name": "outsider-sender", "nonce": "synthetic-outsider-sender"})
	if first["agent_id"] == nil || primary["agent_id"] == first["agent_id"] || sender["token"] == nil {
		t.Fatal("setup: missing fixture seats")
	}
	secondaryMailboxSend(t, f, sender["token"], first["agent_id"].(string), "native-custody-secret-marker")
	// The hook input alone is not a native principal. Remove only our
	// synthetic parent sidecar, not any real harness state.
	path := writeCustodySession(t, f.dir, recoveryFixtureThread)
	if !strings.HasPrefix(path, filepath.Join(f.dir, ".claude", "sessions")) {
		t.Fatal("setup: sidecar escaped private HOME")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	got := replacementFixtureHook(t, f, recoveryFixtureThread, "SessionStart")
	if strings.Contains(string(marshalFixtureResult(t, got)), "native-custody-secret-marker") {
		t.Fatal("unverified hook input unlocked the saved replacement mailbox")
	}
}
