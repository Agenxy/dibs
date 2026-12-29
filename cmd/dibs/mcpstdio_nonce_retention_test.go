// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procinfo"
)

func TestRegisterCompactsScopedNonceCacheAndRetainsRecovery(t *testing.T) {
	dir, project := t.TempDir(), t.TempDir()
	t.Setenv("DIBS_DIR", dir)
	project, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, scopedNonceStore)
	active := nonceCacheName("worker", "codex-thread:current")
	idle := nonceCacheName("worker", "codex-thread:idle")
	held := nonceCacheName("legacy", "codex-thread:legacy-owner")
	unknown := nonceCacheName("worker", "codex-thread:before-tracking")
	old := time.Now().AddDate(-1, 0, 0).Unix()
	oldThread := fmt.Sprintf(`{"kind":"codex-thread","last_used":%d}`, old)
	ownerKey := "owner:v1:" + canonicalNonceKey(project, "legacy")
	before := map[string]string{
		canonicalNonceKey(project, active):  "current-fixture",
		nonceKey(project, active):           "current-fixture",
		"scope:v1:" + active:                oldThread,
		canonicalNonceKey(project, idle):    "expired-fixture",
		"scope:v1:" + idle:                  oldThread,
		canonicalNonceKey(project, held):    "legacy-fixture",
		"scope:v1:" + held:                  oldThread,
		ownerKey:                            held,
		canonicalNonceKey(project, unknown): "opaque-fixture",
		nonceKey(project, unknown):          "opaque-fixture",
	}
	if err := writeNonces(path, before); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"name": "worker", "cwd": project}
	if err := enrichNonce(args, "", "codex-thread:current"); err != nil {
		t.Fatal(err)
	}
	if args["nonce"] != "current-fixture" {
		t.Fatal("registration lost the active scope's cached nonce")
	}
	acceptScopedNonceFixture(t, args)
	after, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if after[canonicalNonceKey(project, idle)] != "" || after["scope:v1:"+idle] != "" {
		t.Error("expired scoped credentials stayed in the cache")
	}
	if after[nonceKey(project, unknown)] != "" {
		t.Error("redundant exact-path copy stayed in the cache")
	}
	if after[ownerKey] != held || after[canonicalNonceKey(project, held)] != "legacy-fixture" {
		t.Error("compaction discarded the legacy ownership fence or its credential")
	}
	if after[canonicalNonceKey(project, unknown)] != "opaque-fixture" {
		t.Error("compaction guessed the age of an opaque pre-upgrade scope")
	}
}

func TestRegisterPrunesDeadBridgeScopesAndRetainsTheLiveIncarnation(t *testing.T) {
	if !procinfo.Native {
		t.Skip("this host has no native process evidence")
	}
	started, err := procinfo.Start(os.Getpid())
	if err != nil {
		t.Fatal("observe test process:", err)
	}
	dir, project := t.TempDir(), t.TempDir()
	t.Setenv("DIBS_DIR", dir)
	path := filepath.Join(dir, scopedNonceStore)
	liveScope := fmt.Sprintf("bridge-process:%d:%s", os.Getpid(), procinfo.Stamp(started))
	reusedScope := fmt.Sprintf("bridge-process:%d:%s", os.Getpid(), procinfo.Stamp(started.Add(-time.Hour)))
	live := nonceCacheName("worker", liveScope)
	reused := nonceCacheName("worker", reusedScope)
	now := time.Now()
	before := map[string]string{
		canonicalNonceKey(project, live):   "still-live-fixture",
		canonicalNonceKey(project, reused): "earlier-incarnation-fixture",
	}
	noteNonceScopeUse(before, live, liveScope, now.AddDate(-1, 0, 0))
	noteNonceScopeUse(before, reused, reusedScope, now)
	if err := writeNonces(path, before); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"name": "worker", "cwd": project}
	if err := enrichNonce(args, "", "codex-thread:current"); err != nil {
		t.Fatal(err)
	}
	acceptScopedNonceFixture(t, args)
	after, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if after[canonicalNonceKey(project, live)] != "still-live-fixture" {
		t.Error("expired observation time overrode the kernel's live process evidence")
	}
	if after[canonicalNonceKey(project, reused)] != "" || after[nonceScopePrefix+reused] != "" {
		t.Error("a reused PID shielded a process scope from compaction")
	}
}

func TestRegisterExpiresUnseenOpaqueScopesAfterMigrationGrace(t *testing.T) {
	dir, project := t.TempDir(), t.TempDir()
	t.Setenv("DIBS_DIR", dir)
	path := filepath.Join(dir, scopedNonceStore)
	active := nonceCacheName("worker", "codex-thread:current")
	old := nonceCacheName("worker", "codex-thread:never-returned")
	if err := writeNonces(path, map[string]string{
		canonicalNonceKey(project, active): "returning-fixture",
		canonicalNonceKey(project, old):    "retired-fixture",
		nonceScopeFirstSweep:               fmt.Sprint(time.Now().AddDate(-1, 0, 0).Unix()),
	}); err != nil {
		t.Fatal(err)
	}
	args := map[string]any{"name": "worker", "cwd": project}
	if err := enrichNonce(args, "", "codex-thread:current"); err != nil {
		t.Fatal(err)
	}
	acceptScopedNonceFixture(t, args)
	after, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if args["nonce"] != "returning-fixture" || after[canonicalNonceKey(project, active)] != "returning-fixture" {
		t.Error("the current registration lost its pre-upgrade nonce")
	}
	if after[canonicalNonceKey(project, old)] != "" {
		t.Error("an unused scope outlived its migration grace period")
	}
}

func TestStdioRegistrationRemovesAbandonedNonceWrites(t *testing.T) {
	f := newRecoveryStdio(t)
	project := t.TempDir()
	oldTemp := filepath.Join(f.dir, ".nonces-123")
	freshTemp := filepath.Join(f.dir, ".nonces-456")
	otherFile := filepath.Join(f.dir, ".nonces-note")
	interrupted := filepath.Join(f.dir, ".nonces-scoped-pending")
	for _, path := range []string{oldTemp, freshTemp, otherFile, interrupted} {
		writeJoinFixture(t, path, "partial fixture")
	}
	old := time.Now().AddDate(0, 0, -7)
	for _, path := range []string{oldTemp, otherFile} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		recoveryStdioOK(t, f.call("register", map[string]any{"name": "worker", "cwd": project}))
	}
	if _, err := os.Stat(oldTemp); !os.IsNotExist(err) {
		t.Errorf("abandoned nonce write still exists: %v", err)
	}
	if _, err := os.Stat(interrupted); !os.IsNotExist(err) {
		t.Errorf("interrupted scoped compaction still exists: %v", err)
	}
	for _, path := range []string{freshTemp, otherFile, filepath.Join(f.dir, scopedNonceStore)} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("registration removed %s: %v", filepath.Base(path), err)
		}
	}
}

func TestStdioCompactsRepeatedChoicesWithoutChangingRecovery(t *testing.T) {
	f := newRecoveryStdio(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const shared = "repeated-legacy-credential-fixture"
	before := map[string]string{}
	var scopes []string
	for i := range 400 {
		name := nonceCacheName("worker", fmt.Sprintf("codex-thread:old-%d", i))
		key := canonicalNonceKey(root, name)
		before[key], before[key+"\x00choice"], before[key+"\x00"+fmtNonceDigest(shared)] = shared, shared, shared
		scopes = append(scopes, name)
	}
	owner := scopedNonceOwnerPrefix + canonicalNonceKey(root, "worker")
	before[owner] = scopes[0]
	writeNamedRecoveryCache(t, f.dir, scopedNonceStore, before)
	path := filepath.Join(f.dir, scopedNonceStore)
	initial, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	recoveryStdioOK(t, f.call("register", map[string]any{"name": "worker", "cwd": root, "nonce": "another-session"}))
	after, err := readNonceStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if after[owner] != scopes[0] {
		t.Error("compaction lost the old ownership fence")
	}
	for _, name := range scopes {
		want := nonceCandidatesIn(before, root, name)
		got := nonceCandidatesIn(after, root, name)
		if !slices.Equal(want, []string{shared}) || !slices.Equal(got, want) {
			t.Fatal("compaction changed a legacy scope's credential")
		}
	}
	final, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if final.Size() >= initial.Size()*4/5 {
		t.Errorf("repeated aliases were not compacted: %d to %d bytes", initial.Size(), final.Size())
	}
}

func TestStdioRefusedExplicitRegistrationLeavesNoDurableAlias(t *testing.T) {
	const chosen = "selected-credential-fixture"
	for _, mode := range []string{"argument", "pin"} {
		t.Run(mode, func(t *testing.T) {
			var pin string
			if mode == "pin" {
				pin = chosen
			}
			f := newRecoveryStdioWithPin(t, pin)
			root := t.TempDir()
			args := map[string]any{"name": "worker", "cwd": root, "kind": "invalid"}
			if mode == "argument" {
				args["nonce"] = chosen
			}
			thread := f.thread
			for i := range 8 {
				f.thread = fmt.Sprintf("01a10520-0000-7000-8000-%012d", i+100)
				if got := f.call("register", args); got["code"] != "E_BAD_KIND" || got["recovery_cache_note"] != nil {
					t.Fatalf("setup: expected the daemon's kind refusal, got %v", got)
				}
			}
			path := filepath.Join(f.dir, scopedNonceStore)
			after, err := readNonceStore(path)
			if err != nil || len(after) != 0 {
				t.Errorf("refused explicit registrations added %d cache entries: %v", len(after), err)
			}
			f.thread = thread
			delete(args, "kind")
			recoveryStdioOK(t, f.call("register", args))
			after, err = readNonceStore(path)
			name := nonceCacheName("worker", "codex-thread:"+thread)
			if got := nonceCandidatesIn(after, root, name); err != nil || !slices.Equal(got, []string{chosen}) {
				t.Errorf("accepted explicit registration was not recoverable: %v", err)
			}
		})
	}
}

func acceptScopedNonceFixture(t *testing.T, args map[string]any) {
	t.Helper()
	request, err := json.Marshal(map[string]any{
		"id": 1, "method": "tools/call", "params": map[string]any{
			"name": "register", "arguments": args, "_meta": map[string]any{"threadId": "current"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reply := []byte(`{"id":1,"result":{"content":[{"text":"{\"token\":\"fixture\",\"agent_id\":\"worker\"}"}]}}`)
	advice, maintain := rememberRegistrationNonce(request, reply, "", false)
	if advice.note != "" {
		t.Fatal("setup: accepted fixture could not save its recovery value")
	}
	if maintain != nil {
		maintain() // accepted fixture reply has been delivered, like forward's stdout path
	}
}
