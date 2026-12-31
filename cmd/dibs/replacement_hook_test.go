// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/mcp"
	"github.com/agenxy/dibs/internal/plugins"
	"github.com/agenxy/dibs/internal/procexec"
)

func TestReplacementHookProcess(t *testing.T) {
	if os.Getenv("DIBS_TEST_REPLACEMENT_HOOK") != "1" {
		return
	}
	started := time.Now()
	if err := hookPoll([]string{"--claude-plugin"}); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("DIBS_TEST_HOOK_TIMING") == "1" {
		fmt.Fprintf(os.Stderr, "hook-duration-ns:%d\n", time.Since(started).Nanoseconds())
	}
	exitCLI(0)
}

// The command is the installed SessionStart entry, invoked by the same native
// parent as the managed stdio bridge. No test sets a native binding or a hook
// token. Stop must enter through the same production door, not a setter that
// the installed hook never calls.
type replacementHookOptions struct {
	prompt  string
	elapsed *time.Duration
}

func replacementFixtureHook(
	t *testing.T, f *recoveryStdio, session, event string, options ...replacementHookOptions,
) map[string]any {
	t.Helper()
	return replacementFixtureHookCommand(t, f, session, event, "", "", options...)
}

func replacementFixtureHookCommand(
	t *testing.T, f *recoveryStdio, session, event, command, binDir string, options ...replacementHookOptions,
) map[string]any {
	t.Helper()
	var opts replacementHookOptions
	if len(options) != 0 {
		opts = options[0]
	}
	cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestReplacementHookProcess$")
	if command != "" {
		// Execute the shipped hook definition itself, including the existing
		// shell wrapper. This Go fixture authors no replacement shell script.
		cmd = procexec.Command(t.Context(), "/bin/sh", "-c", command)
	}
	cmd.Env = []string{
		"DIBS_TEST_REPLACEMENT_HOOK=1", "HOME=" + f.dir, "USERPROFILE=" + f.dir,
		"DIBS_DIR=" + f.dir, "DIBS_ADDR=" + strings.TrimPrefix(f.srv.URL, "http://"),
		"DIBS_HOST_ID=recovery-host", "SYSTEMROOT=" + os.Getenv("SYSTEMROOT"),
		"TMPDIR=" + os.TempDir(), "TEMP=" + os.TempDir(),
		cliFixtureRootEnv + "=" + serviceFixtureRoot,
		"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	if opts.elapsed != nil {
		cmd.Env = append(cmd.Env, "DIBS_TEST_HOOK_TIMING=1", cliScratchBaseEnv+"="+t.TempDir())
	}
	input := map[string]any{
		"session_id": session, "hook_event_name": event, "stop_hook_active": true,
	}
	if opts.prompt != "" {
		input["prompt"] = opts.prompt
	}
	body, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdin = strings.NewReader(string(body))
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("setup: real native lifecycle hook failed: %v", err)
	}
	if opts.elapsed != nil {
		value := strings.TrimSpace(strings.TrimPrefix(diagnostic.String(), "hook-duration-ns:"))
		nanoseconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil || nanoseconds < 0 {
			t.Fatal("setup: hook helper did not record its duration before race-runtime teardown")
		}
		*opts.elapsed = time.Duration(nanoseconds)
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

func TestInstalledClaudeMailboxHooksEndToEnd(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	plugin, ok := plugins.For("claude-code")
	if !ok {
		t.Fatal("setup: no shipped Claude plugin")
	}
	var definition struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
	}
	if err := json.Unmarshal([]byte(plugin.Files["hooks/hooks.json"]), &definition); err != nil {
		t.Fatal(err)
	}
	bin := buildProductionBridge(t)
	// One competing CPU-bound worker inside this admitted lab job measures
	// command latency under load, not only on an otherwise idle fixture.
	stopLoad, loadDone := make(chan struct{}), make(chan uint64, 1)
	go func() {
		work := uint64(1)
		for {
			select {
			case <-stopLoad:
				loadDone <- work
				return
			default:
				for range 10000 {
					work = work*6364136223846793005 + 1
				}
				runtime.Gosched()
			}
		}
	}()
	defer func() { close(stopLoad); <-loadDone }()
	f, _ := nativeMailboxFixture(t, false)
	seat := custodyFixtureCall(t, f, "register", map[string]any{"name": "installed-hook-seat"})
	sender := f.direct(t, "register", map[string]any{"name": "installed-hook-sender", "nonce": "synthetic-installed-hook-sender"})
	id, ok := seat["agent_id"].(string)
	if !ok || sender["token"] == nil {
		t.Fatal("setup: missing actual mailboxes")
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		entries := definition.Hooks[event]
		if len(entries) == 0 || len(entries[0].Hooks) != 1 || entries[0].Hooks[0].Type != "command" {
			t.Fatalf("installed %s definition never enters the verified command hook", event)
		}
		for attempt := range 3 {
			mail := secondaryMailboxSend(t, f, sender["token"], id, "installed-hook-"+event)
			start := time.Now()
			got := replacementFixtureHookCommand(t, f, recoveryFixtureThread, event, entries[0].Hooks[0].Command, filepath.Dir(bin))
			t.Logf("installed %s native command under one CPU worker trial=%d elapsed=%s", event, attempt+1, time.Since(start))
			if !strings.Contains(string(marshalFixtureResult(t, got)), fmt.Sprintf("#%.0f", mail["msg_serial"])) {
				t.Fatalf("installed %s definition did not deliver real mailbox mail", event)
			}
			legacy := f.direct(t, "hook_poll", map[string]any{"session_id": recoveryFixtureThread, "event": "Stop", "strict_output": "true"})
			if len(legacy) != 0 {
				t.Fatalf("old installed hook repeated the command hook's item: %v", legacy)
			}
		}
	}
}

func TestReplacementMailboxHookAfterSocketSurrender(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("verified Unix credentials")
	}
	for _, event := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
		t.Run(event, func(t *testing.T) {
			f, listener := replacementHookSocketFixture(t)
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
			// Keep the socket inode, but close its listener. Unlike an ordinary
			// file (ENOTSOCK on Mac, ECONNREFUSED on Linux), this is an immediate
			// gone-socket failure on both platforms, not the ambiguous retry.
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}
			if connection, err := net.DialTimeout("unix", f.wakeSocket, time.Second); !errors.Is(err, syscall.ECONNREFUSED) {
				if connection != nil {
					_ = connection.Close()
				}
				t.Fatal("setup: closed fixture socket did not produce ECONNREFUSED")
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

func replacementHookSocketFixture(t *testing.T) (*recoveryStdio, *net.UnixListener) {
	t.Helper()
	f, _ := nativeMailboxFixture(t, false)
	f.wakeSocket = sockPath(t)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: f.wakeSocket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = listener.Close(); _ = os.Remove(f.wakeSocket) })
	path := filepath.Join(f.dir, "dibs.toml")
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(raw, []byte("sockets = false")) {
		t.Fatal("setup: fixture has no explicit disabled socket policy")
	}
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("sockets = false"), []byte("sockets = true"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	f.restart()
	initializeRefusedResumeBridge(t, f)
	return f, listener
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
	wrong := replacementFixtureHook(t, f, "01a10520-0000-7000-8000-000000000099", "SessionStart")
	if strings.Contains(string(marshalFixtureResult(t, wrong)), "native-custody-secret-marker") {
		t.Fatal("a different native session unlocked the saved replacement mailbox")
	}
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

func TestClaudeNativeHookFailureIsSilentAndLeavesMailUnseen(t *testing.T) {
	for _, failure := range []string{"old-daemon", "timeout", "inaccessible-custody", "wrong-board"} {
		t.Run(failure, func(t *testing.T) {
			f, _ := nativeMailboxFixture(t, false)
			seat := custodyFixtureCall(t, f, "register", map[string]any{"name": "silent-hook-seat"})
			sender := f.direct(t, "register", map[string]any{"name": "silent-hook-sender", "nonce": "synthetic-silent-hook-sender"})
			id, ok := seat["agent_id"].(string)
			if !ok || sender["token"] == nil {
				t.Fatal("setup: missing actual mailboxes")
			}
			mail := secondaryMailboxSend(t, f, sender["token"], id, "silent-hook-still-unseen")
			path := filepath.Join(f.dir, scopedNonceStore)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "old-daemon":
				var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"method not found"}}`)
				})
				f.nativeHookAPI.Store(&handler)
			case "timeout":
				var handler http.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
				f.nativeHookAPI.Store(&handler)
			case "inaccessible-custody":
				if err := os.WriteFile(path, []byte("unreadable fixture record"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "wrong-board":
				var entries map[string]string
				if err := json.Unmarshal(original, &entries); err != nil {
					t.Fatal(err)
				}
				entries[newBridgeCredentialStore(f.dir, "claude:"+recoveryFixtureThread, "recovery-host").ownerKey] = "foreign-board"
				writeNamedRecoveryCache(t, f.dir, scopedNonceStore, entries)
			}
			start := time.Now()
			var hookElapsed time.Duration
			opts := replacementHookOptions{elapsed: &hookElapsed}
			if got := replacementFixtureHook(t, f, recoveryFixtureThread, "Stop", opts); len(got) != 0 {
				t.Fatalf("%s was not silent0: %v", failure, got)
			}
			if hookElapsed > 3*time.Second {
				t.Fatalf("aggregate hook deadline was not bounded: %s", hookElapsed)
			}
			if elapsed := time.Since(start); elapsed > 6*time.Second {
				t.Fatalf("hook helper did not terminate after its bounded call and race teardown: %s", elapsed)
			}
			f.nativeHookAPI.Store(nil)
			if err := os.WriteFile(path, original, 0o600); err != nil {
				t.Fatal(err)
			}
			got := replacementFixtureHook(t, f, recoveryFixtureThread, "Stop")
			if !strings.Contains(string(marshalFixtureResult(t, got)), fmt.Sprintf("#%.0f", mail["msg_serial"])) {
				t.Fatal("failed native hook spent an unseen mailbox item")
			}
		})
	}
}

func TestClaudeNativeHookNeverForwardsPrompt(t *testing.T) {
	f, _ := nativeMailboxFixture(t, false)
	seat := custodyFixtureCall(t, f, "register", map[string]any{"name": "prompt-private-seat"})
	if seat["agent_id"] == nil {
		t.Fatal("setup: no saved custody")
	}
	const prompt = "synthetic private prompt that must never leave this process"
	observed := make(chan []byte, 2)
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		observed <- body
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	})
	f.nativeHookAPI.Store(&handler)
	if output := replacementFixtureHook(t, f, recoveryFixtureThread, "UserPromptSubmit", replacementHookOptions{prompt: prompt}); len(output) != 0 {
		t.Fatal("quiet prompt hook did not exit0 silently")
	}
	for _, method := range []string{mcp.NativeHookOfferMethod, mcp.NativeHookPollMethod} {
		select {
		case body := <-observed:
			var sent struct{ Params map[string]any }
			if err := json.Unmarshal(body, &sent); err != nil || methodOf(body) != method ||
				len(sent.Params) != 2 || sent.Params["session_id"] != recoveryFixtureThread || sent.Params["event"] != "UserPromptSubmit" {
				t.Fatal("native hook transport sent fields beyond the session and event")
			}
		default:
			t.Fatalf("setup: verified hook did not reach %s", method)
		}
	}
}
