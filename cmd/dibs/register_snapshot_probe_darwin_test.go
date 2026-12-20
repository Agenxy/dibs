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

	"github.com/agenxy/dibs/internal/procinfo"
	"github.com/agenxy/dibs/internal/testexec"
)

// The overlay stalls only the real native table boundary, not bridgeSurface,
// the HTTP reply, or a replacement registration algorithm.
func TestRegisterSnapshotBudgetProbe(t *testing.T) {
	if os.Getenv("DIBS_TEST_REGISTER_SNAPSHOT_PROBE") != "1" {
		return
	}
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
	write("internal/procinfo/process_darwin.go", `"math"`, `"math"; "os"; "runtime"`, "")
	kernel := filepath.Join(root, "internal/procinfo/process_darwin.go")
	source, err := os.ReadFile(replacements[kernel])
	if err != nil {
		t.Fatal(err)
	}
	const native = `unix.SysctlKinfoProcSlice("kern.proc.all")`
	if strings.Count(string(source), native) != 1 {
		t.Fatal("setup: native snapshot boundary changed")
	}
	observed := strings.Replace(string(source), native, "snapshotProbeKernel()", 1) + snapshotProbeKernel
	if err := os.WriteFile(replacements[kernel], []byte(observed), 0o600); err != nil {
		t.Fatal(err)
	}
	const launch = `cmd := exec.Command(executable, "-test.run=^TestSocketEconomyBridgeHelper$")`
	write("cmd/dibs/socket_economy_test.go", launch, "seedSnapshotRetentionProbe(t, dir)\n\t"+launch, "")
	raw, err := json.Marshal(map[string]any{"Replace": replacements})
	if err != nil {
		t.Fatal(err)
	}
	overlay, binary := filepath.Join(dir, "overlay.json"), filepath.Join(dir, "snapshot-register.test")
	if err := os.WriteFile(overlay, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	compile := exec.CommandContext(ctx, "go", "test", "-c", "-race", "-overlay="+overlay, "-o", binary, "./cmd/dibs")
	compile.Dir = root
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("setup: compile native boundary control: %v\n%s", err, out)
	}
	testexec.PrepareExecutable(t, exec.Command(binary, "--dibs-test-prepare"))
	for _, mode := range []string{"background", "retention", "daemon"} {
		t.Run(mode, func(t *testing.T) {
			receipt := filepath.Join(t.TempDir(), "kernel-receipt")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "-test.run=^TestRegisterSnapshotBudgetProbeInner$", "-test.v")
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
	t.Logf("real fixture and stdio registration completed in %s", time.Since(started))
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
func snapshotProbeKernel() ([]unix.KinfoProc,error) {
 mode:=os.Getenv("DIBS_TEST_SNAPSHOT_MODE")
 bridge:=os.Getenv("DIBS_TEST_SOCKET_ECONOMY_BRIDGE")=="1"
 if mode!="" && ((mode=="daemon" && !bridge) || (mode!="daemon" && bridge)) {
  receipt:=os.Getenv("DIBS_TEST_SNAPSHOT_RECEIPT")
  f,err:=os.OpenFile(receipt,os.O_CREATE|os.O_WRONLY|os.O_APPEND,0600)
  if err!=nil {panic(err)}
  fmt.Fprintln(f,"kernel entered")
  var pcs [20]uintptr
  frames:=runtime.CallersFrames(pcs[:runtime.Callers(2,pcs[:])])
  for { frame,more:=frames.Next(); fmt.Fprintln(f,"caller",frame.Function); if !more {break} }
  f.Close()
  time.Sleep(6*time.Second) // intentionally ignores ctx, like an uninterruptible kernel call
 }
 return unix.SysctlKinfoProcSlice("kern.proc.all")
}
`
