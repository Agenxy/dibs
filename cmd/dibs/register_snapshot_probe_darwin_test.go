// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/procinfo"
	"github.com/agenxy/dibs/internal/testexec"
)

// The overlay stalls only the real native table boundary, not bridgeSurface,
// the HTTP reply, or a replacement registration algorithm.
func TestRegisterSnapshotBudgetProbe(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Clean(filepath.Join(wd, "..", ".."))
	dir := t.TempDir()
	replacements := map[string]string{}
	write := func(relative, needle, replacement, suffix string) {
		t.Helper()
		original := filepath.Join(root, relative)
		source, err := os.ReadFile(original)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(source), needle) != 1 {
			t.Fatalf("setup: native control edge changed in %s", relative)
		}
		updated := strings.Replace(string(source), needle, replacement, 1) + suffix
		path := filepath.Join(dir, filepath.Base(original))
		if err := os.WriteFile(path, []byte(updated), 0o600); err != nil {
			t.Fatal(err)
		}
		replacements[original] = path
	}
	write("internal/procinfo/snapshot_darwin.go", `"fmt"`, `"fmt"; "os"; "runtime"`, "")
	kernel := filepath.Join(root, "internal/procinfo/snapshot_darwin.go")
	source, err := os.ReadFile(replacements[kernel])
	if err != nil {
		t.Fatal(err)
	}
	const native = `unix.SysctlRaw("kern.proc.all")`
	if strings.Count(string(source), native) != 1 {
		t.Fatal("setup: native snapshot boundary changed")
	}
	observed := strings.Replace(string(source), native, "snapshotProbeKernel()", 1) + snapshotProbeKernel
	if err := os.WriteFile(replacements[kernel], []byte(observed), 0o600); err != nil {
		t.Fatal(err)
	}
	const launch = `cmd := exec.Command(executable, "-test.run=^TestSocketEconomyBridgeHelper$")`
	write("cmd/dibs/socket_economy_test.go", launch, "seedSnapshotRetentionProbe(t, dir)\n\t"+launch, "")
	const flush = `return s.w.Flush()`
	write("cmd/dibs/mcpstdio.go", flush,
		"err := s.w.Flush()\n\tif err == nil && agentTokenIn(b) != \"\" { recordSnapshotReplyStage(\"stdout-flushed\") }\n\treturn err", "")
	const housekeeping = "func maintainAcceptedNonceScope(name string) {"
	write("cmd/dibs/mcpstdio_nonce.go", housekeeping,
		housekeeping+"\n\trecordSnapshotReplyStage(\"housekeeping-entered\")", "")
	raw, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay, binary := filepath.Join(dir, "overlay.json"), filepath.Join(dir, "snapshot-register.test")
	if err := os.WriteFile(overlay, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Compile each helper once against the package deadline. The 30-second
	// probe budgets below start only when the prepared helpers run.
	buildCtx, cancelBuild := testexec.BuildContext(t, 90*time.Second)
	defer cancelBuild()
	build := func(binary, pkg string) {
		t.Helper()
		compile := procexec.Command(buildCtx, "go", "test", "-c", "-race", "-overlay="+overlay,
			"-ldflags=-X github.com/agenxy/dibs/internal/build.Version="+build.Version, "-o", binary, pkg)
		compile.Dir = root
		if out, err := compile.CombinedOutput(); err != nil {
			t.Fatalf("setup: compile native boundary control: %v\n%s", err, out)
		}
		prepare := "-test.run=^$"
		if pkg == "./cmd/dibs" {
			prepare = "--dibs-test-prepare"
		}
		testexec.PrepareExecutable(t, exec.Command(binary, prepare))
	}
	build(binary, "./cmd/dibs")
	relay := filepath.Join(dir, "snapshot-relay.test")
	build(relay, "./internal/mcp")
	cancelBuild()
	for _, mode := range []string{"background", "retention", "daemon", "relay", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			receipt := filepath.Join(t.TempDir(), "kernel-receipt")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			executable, test := binary, "^TestRegisterSnapshotBudgetProbeInner$"
			if mode == "relay" {
				executable, test = relay, "^TestClaudeRelayNativeSnapshotUnavailable$"
			}
			if mode == "shutdown" {
				executable, test = relay, "^TestBridgeObservationNativeSnapshotShutdown$"
			}
			cmd := procexec.Command(ctx, executable, "-test.run="+test, "-test.v")
			if mode == "relay" || mode == "shutdown" {
				cmd.Dir = filepath.Join(root, "internal", "mcp")
			}
			cmd.Env = append(os.Environ(), "DIBS_TEST_SNAPSHOT_MODE="+mode, "DIBS_TEST_SNAPSHOT_RECEIPT="+receipt)
			out, runErr := cmd.CombinedOutput()
			proof, err := os.ReadFile(receipt)
			if err != nil || !strings.Contains(string(proof), "kernel entered") {
				t.Fatalf("setup: real native stall was not entered: %q %v\n%s", proof, err, out)
			}
			t.Logf("native stall receipt: %s\n%s", proof, out)
			if runErr != nil {
				t.Fatalf("real stdio registration lost its existing reply budget: %v", runErr)
			}
		})
	}
}

func TestRegisterSnapshotBudgetProbeInner(t *testing.T) {
	if os.Getenv("DIBS_TEST_SNAPSHOT_MODE") == "" {
		return
	}
	sid := "71f97290-0001-4000-8000-333333333333"
	sock := sockPath(t)
	started := time.Now()
	// This test measures registration, not subsequent self-wake attachment.
	// Explicit ownership is the existing fixture's separate-route mode.
	f := newEconomyFixtureAt(t, sid, sock, nil, economyIdentity{session: sid, socket: sock})
	if f.worker == "" {
		t.Fatal("setup: actual registration returned no credential")
	}
	if os.Getenv("DIBS_TEST_SNAPSHOT_MODE") == "retention" {
		// The next real request is a barrier: the sequential bridge loop has
		// finished post-reply housekeeping before reading it. No sleep guesses.
		f.stdio(t, "check_in", map[string]any{"token": f.worker})
		dir := filepath.Dir(f.diagnostics.path)
		all, err := readNonceStore(filepath.Join(dir, scopedNonceStore))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for key, value := range all {
			if strings.HasPrefix(key, "dir:v1:") && value == "live-fixture-only-nonce" {
				found = true
			}
		}
		if !found {
			t.Fatal("unknown native inventory discarded the old live credential")
		}
		proof, err := os.ReadFile(os.Getenv("DIBS_TEST_SNAPSHOT_RECEIPT"))
		if err != nil {
			t.Fatal(err)
		}
		flushed := strings.Index(string(proof), "stdout-flushed")
		housekeeping := strings.Index(string(proof), "housekeeping-entered")
		if flushed < 0 || housekeeping <= flushed {
			t.Fatalf("housekeeping ran before a real stdout flush: %s", proof)
		}
	}
	t.Logf("real fixture and stdio registration completed in %s", time.Since(started))
}

func recordSnapshotReplyStage(stage string) {
	if os.Getenv("DIBS_TEST_SNAPSHOT_MODE") != "retention" {
		return
	}
	f, err := os.OpenFile(os.Getenv("DIBS_TEST_SNAPSHOT_RECEIPT"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		panic(err)
	}
	_, err = f.WriteString(stage + "\n")
	if err != nil {
		panic(err)
	}
	if err := f.Close(); err != nil {
		panic(err)
	}
}

func seedSnapshotRetentionProbe(t *testing.T, dir string) {
	t.Helper()
	if os.Getenv("DIBS_TEST_SNAPSHOT_MODE") != "retention" {
		return
	}
	started, err := procinfo.Start(os.Getpid())
	if err != nil {
		t.Fatal("setup: observe live nonce owner:", err)
	}
	scope := "bridge-process:" + strconv.Itoa(os.Getpid()) + ":" + procinfo.Stamp(started)
	name := nonceCacheName("still-live", scope)
	all := map[string]string{canonicalNonceKey(dir, name): "live-fixture-only-nonce"}
	noteNonceScopeUse(all, name, scope, time.Now().AddDate(-1, 0, 0))
	if err := writeNonces(filepath.Join(dir, scopedNonceStore), all); err != nil {
		t.Fatal("setup: write old live scope:", err)
	}
}

const snapshotProbeKernel = `
func snapshotProbeKernel() ([]byte,error) {
 mode:=os.Getenv("DIBS_TEST_SNAPSHOT_MODE")
 bridge:=os.Getenv("DIBS_TEST_SOCKET_ECONOMY_BRIDGE")=="1"
 if ((mode=="daemon" || mode=="relay" || mode=="shutdown") && !bridge) || ((mode=="background" || mode=="retention") && bridge) {
  receipt:=os.Getenv("DIBS_TEST_SNAPSHOT_RECEIPT")
  f,err:=os.OpenFile(receipt,os.O_CREATE|os.O_WRONLY|os.O_APPEND,0600)
  if err!=nil {panic(err)}
  fmt.Fprintln(f,"kernel entered")
  var pcs [20]uintptr
  frames:=runtime.CallersFrames(pcs[:runtime.Callers(2,pcs[:])])
  for { frame,more:=frames.Next(); fmt.Fprintln(f,"caller",frame.Function); if !more {break} }
  f.Close()
  <-time.After(6*time.Second) // intentionally ignores ctx, like an uninterruptible kernel call
 }
 return unix.SysctlRaw("kern.proc.all")
}
`
