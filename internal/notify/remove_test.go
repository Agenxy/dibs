// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package notify

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestMessageIDsAreScopedAndValidated(t *testing.T) {
	a, err := MessageID("board-A", 7)
	if err != nil {
		t.Fatal(err)
	}
	b, err := MessageID("board-B", 7)
	if err != nil || a == b {
		t.Fatalf("board collision: %q %q %v", a, b, err)
	}
	for _, node := range []string{"", "board.A", "board/A", "board,A", "board\nA"} {
		if _, err := MessageID(node, 7); err == nil {
			t.Fatalf("accepted injected node %q", node)
		}
	}
	if _, err := MessageID("board-A", 0); err == nil {
		t.Fatal("accepted zero serial")
	}
	if result := RemoveMessages("board-A", make([]uint64, CleanupBatch+1)); result.State != "failed" {
		t.Fatalf("unbounded batch: %+v", result)
	}
}

func TestPublicMessageNotificationAndCleanupUseInstalledHelper(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS native-helper lookup")
	}
	if os.Getenv("DIBS_TEST_CLEANUP_DRIVER") == "1" {
		// The parent put copies of this test binary at both lookup paths.
		// Clear the gate's kill switch only inside that isolated child: the
		// helper asserts argv and writes receipts, never calls the desktop OS.
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		self, err = filepath.EvalSymlinks(self)
		if err != nil || helper() != filepath.Join(filepath.Dir(self), helperName) {
			t.Fatalf("setup: private copied helper is not the actual lookup beside %q: %v", self, err)
		}
		t.Setenv(silenceEnv, "")
		capture := filepath.Join(t.TempDir(), "withdraw-command")
		t.Setenv("DIBS_TEST_WITHDRAW_CAPTURE", capture)
		state := ""
		choice, err := AskMessage("board-A", 7, "fixture", "fixture", func(s string) { state = s }, "Yes")
		if err != nil || choice != "Yes" || state != "posted" {
			t.Fatalf("keyed posting: %q %q %v", choice, state, err)
		}
		t.Setenv("DIBS_TEST_CLEANUP_MODE", "crash") // a transient helper must NOT run while the owner lives
		answerCtx, stopAnswer := context.WithCancel(context.Background())
		defer stopAnswer()
		untrack := trackNativeAsk("dibs.msg.board-A.7", stopAnswer)
		defer untrack()
		if result := WithdrawBanners("board-A", []uint64{7}); result.State != "requested" {
			t.Fatalf("banner-only handover: %+v", result)
		}
		deadline := time.Now().Add(3 * time.Second)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			data, err := os.ReadFile(capture)
			if err == nil && string(data) == "dibs.msg.board-A.7" {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("public handover never reached its broker: %s %v", data, err)
			}
			<-tick.C
		}
		if answerCtx.Err() != nil {
			t.Fatal("handover cancelled an open reply")
		}
		if result := RemoveMessages("board-A", []uint64{7, 8}); result.State != "requested" {
			t.Fatalf("live broker cleanup: %+v", result)
		}
		if answerCtx.Err() == nil {
			t.Fatal("settlement failed to cancel its stale reply")
		}
		// Once that owner exits, the legacy batch-removal contract remains
		// observable. A live broker must not spawn this transient helper.
		nativeBrokerProcess.Lock()
		owner := nativeBrokerProcess.broker
		nativeBrokerProcess.Unlock()
		if owner == nil {
			t.Fatal("public ask never started its owner")
		}
		_ = owner.input.Close()
		<-owner.done
		for _, mode := range []string{"new", "old", "crash"} {
			t.Setenv("DIBS_TEST_CLEANUP_MODE", mode)
			result := RemoveMessages("board-A", []uint64{7, 8})
			want := map[string]string{"new": "requested", "old": "unsupported", "crash": "failed"}[mode]
			if result.State != want || !result.BestEffort {
				t.Fatalf("%s cleanup: %+v", mode, result)
			}
		}
		return
	}
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	driver, helper := filepath.Join(dir, "driver.test"), filepath.Join(dir, helperName)
	if err := os.MkdirAll(filepath.Dir(helper), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{driver, helper} {
		if err := os.WriteFile(path, bytes, 0o700); err != nil {
			t.Fatal(err)
		}
		testexec.PrepareExecutable(t, exec.Command(path, "--dibs-test-prepare"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, driver, "-test.run=^TestPublicMessageNotificationAndCleanupUseInstalledHelper$") // #nosec G204 -- private test binary
	cmd.Env = append(os.Environ(), "DIBS_TEST_RECEIPT_PUBLIC=1", "DIBS_TEST_CLEANUP_DRIVER=1", "DIBS_DIR="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("public notification cleanup wiring: %v\n%s", err, out)
	}
}
