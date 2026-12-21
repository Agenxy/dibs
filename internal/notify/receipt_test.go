// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package notify

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestReceiptChild(t *testing.T) {
	mode := os.Getenv("DIBS_RECEIPT_TEST_CHILD")
	if mode == "" {
		return
	}
	path := os.Getenv("DIBS_NOTIFY_RECEIPT")
	if runtime.GOOS != "windows" {
		for _, check := range []struct {
			path string
			mode os.FileMode
		}{
			{path, 0o600}, {filepath.Dir(path), 0o700},
		} {
			info, err := os.Stat(check.path)
			if err != nil || info.Mode().Perm() != check.mode {
				os.Exit(2)
			}
		}
	}
	if mode == "escape" {
		if err := os.Remove(path); err != nil {
			os.Exit(2)
		}
		if err := os.Symlink(os.Getenv("DIBS_RECEIPT_OUTSIDE"), path); err != nil {
			os.Exit(2)
		}
	}
	if mode == "new" {
		if err := os.WriteFile(os.Getenv("DIBS_NOTIFY_RECEIPT"), []byte(`{"state":"posted"}`), 0o600); err != nil {
			os.Exit(2)
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		if err := os.WriteFile(os.Getenv("DIBS_NOTIFY_RECEIPT"), []byte(`{"state":"dismissed"}`), 0o600); err != nil {
			os.Exit(2)
		}
	}
	os.Exit(0)
}

func asReceiptHelper() {
	if os.Getenv("DIBS_TEST_OUTAGE_DRIVER") == "1" && len(os.Args) == 2 && os.Args[1] == "--status" {
		_, _ = os.Stdout.WriteString(`{"version":1,"authorization_status":"authorized","alert_setting":"enabled"}`)
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "--broker" {
		asBrokerHelper()
		return
	}
	if os.Getenv("DIBS_TEST_DETAIL_DRIVER") == "1" {
		asDetailHelper()
		return
	}
	if os.Getenv("DIBS_TEST_RECEIPT_PRIORITY") == "1" && os.Getenv("DIBS_NOTIFY_TIME_SENSITIVE") != "1" {
		os.Exit(4)
	}
	if os.Getenv("DIBS_TEST_RECEIPT_PRIORITY") == "0" && os.Getenv("DIBS_NOTIFY_TIME_SENSITIVE") != "0" {
		os.Exit(4)
	}
	if os.Getenv("DIBS_TEST_CLEANUP_DRIVER") == "1" {
		if len(os.Args) == 2 && strings.HasPrefix(os.Args[1], "--remove-messages=") {
			mode := os.Getenv("DIBS_TEST_CLEANUP_MODE")
			if mode == "old" {
				os.Exit(2)
			}
			if mode == "crash" {
				os.Exit(3)
			}
			if os.Args[1] != "--remove-messages=dibs.msg.board-A.7,dibs.msg.board-A.8" {
				os.Exit(3)
			}
			_, _ = os.Stdout.WriteString(`{"cleanup":"requested"}`)
			return
		}
		if os.Getenv("DIBS_NOTIFY_ID") != "dibs.msg.board-A.7" {
			os.Exit(3)
		}
	}
	if os.Getenv("DIBS_TEST_FOCUS_DRIVER") == "1" {
		if len(os.Args) == 2 && os.Args[1] == "--settings" {
			_, _ = os.Stdout.WriteString("timeSensitive=0\n")
			return
		}
		for _, arg := range os.Args {
			if arg == "--ask" {
				os.Exit(2)
			}
		}
	}
	if len(os.Args) == 2 && os.Args[1] == "--settings" {
		_, _ = os.Stdout.WriteString("timeSensitive=1\n")
		return
	}
	if err := os.WriteFile(os.Getenv("DIBS_NOTIFY_RECEIPT"), []byte(`{"state":"posted"}`), 0o600); err != nil {
		os.Exit(2)
	}
	if os.Getenv("DIBS_TEST_RECEIPT_OUTCOME") == "timeout" {
		os.Exit(1)
	}
	for i, arg := range os.Args {
		if arg == "--out" && i+1 < len(os.Args) {
			if err := os.WriteFile(os.Args[i+1], []byte("Yes"), 0o600); err != nil {
				os.Exit(2)
			}
		}
	}
	_, _ = os.Stdout.WriteString("Yes\n")
}

// Enter through the public notifier API and its actual installed-helper
// lookup, so a receipt reader wired to neither producer cannot pass this test.
func TestPublicNotificationReceiptUsesTheInstalledHelper(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS installed-helper route")
	}
	if os.Getenv("DIBS_TEST_RECEIPT_PUBLIC") != "" {
		for _, api := range []string{"banner", "priority", "ask", "ignored"} {
			state := ""
			outcome := ""
			switch api {
			case "priority":
				t.Setenv("DIBS_TEST_RECEIPT_PRIORITY", "1")
			case "banner":
				t.Setenv("DIBS_TEST_RECEIPT_PRIORITY", "0")
			default:
				t.Setenv("DIBS_TEST_RECEIPT_PRIORITY", "")
			}
			if api == "ignored" {
				outcome = "timeout"
			}
			t.Setenv("DIBS_TEST_RECEIPT_OUTCOME", outcome)
			receipt := func(s string) { state = s }
			var err error
			switch api {
			case "banner":
				err = BannerWithReceipt(api, "", "fixture", receipt)
			case "priority":
				err = TimeSensitiveBannerWithReceipt(api, "", "fixture", receipt)
			default:
				var choice string
				choice, err = AskWithReceipt(api, "fixture", receipt, "Yes")
				want := "Yes"
				if api == "ignored" {
					want = ""
				}
				if choice != want {
					t.Fatalf("ask choice: %q, %v", choice, err)
				}
			}
			if err != nil || state != "posted" {
				t.Fatalf("%s receipt: %q %v", api, state, err)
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
		content := bytes
		if path == helper {
			content = testexec.NativeFixtureImage(t) // pure asReceiptHelper; driver stays raced
		}
		if err := os.WriteFile(path, content, 0o700); err != nil {
			t.Fatal(err)
		}
		testexec.PrepareExecutable(t, exec.Command(path, "--dibs-test-prepare"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, driver, "-test.run=^TestPublicNotificationReceiptUsesTheInstalledHelper$") // #nosec G204 -- private copy of this test binary
	cmd.Env = append(os.Environ(), "DIBS_NOTIFY=", "DIBS_TEST_RECEIPT_PUBLIC=1", "DIBS_DIR="+t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("notifier producer wiring: %v\n%s", err, out)
	}
}

func TestTimeSensitiveBannerFallsBackWithHonestReceipt(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS osascript fallback")
	}
	if os.Getenv("DIBS_TEST_FALLBACK_DRIVER") == "1" {
		t.Setenv("DIBS_NOTIFY", "")
		var got ReceiptData
		err := TimeSensitiveBannerWithDeliveryReceipt("Dibs", "says", "alert", func(data ReceiptData) { got = data })
		if err != nil || got.State != "posted" || got.RequestedInterruptionLevel != "timeSensitive" ||
			got.EffectiveInterruptionLevel != "active" || got.InterruptionReason != "osascript cannot request Time Sensitive" {
			t.Fatalf("ordinary fallback did not disclose its limit: %+v, %v", got, err)
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"fallback-driver", "osascript"} {
		if err := os.WriteFile(filepath.Join(dir, name), bytes, 0o700); err != nil {
			t.Fatal(err)
		}
		testexec.PrepareExecutable(t, exec.Command(filepath.Join(dir, name), "--dibs-test-prepare"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := procexec.Command(ctx, filepath.Join(dir, "fallback-driver"), "-test.run=^TestTimeSensitiveBannerFallsBackWithHonestReceipt$") // #nosec G204 -- private copy of this test binary
	cmd.Env = append(os.Environ(), "DIBS_TEST_FALLBACK_DRIVER=1", "DIBS_TEST_AS_OSASCRIPT=1", "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fallback producer wiring: %v\n%s", err, out)
	}
}

func TestReceiptArrivesBeforeAQuestionFinishesAndOldHelpersStayUnknown(t *testing.T) {
	for _, mode := range []string{"new", "old", "escape"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "escape" && runtime.GOOS == "windows" {
				t.Skip("symlink creation requires a Windows privilege")
			}
			t.Setenv("DIBS_RECEIPT_TEST_CHILD", mode)
			t.Setenv("DIBS_DIR", t.TempDir())
			outside := filepath.Join(t.TempDir(), "forged-receipt")
			if err := os.WriteFile(outside, []byte(`{"state":"posted"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DIBS_RECEIPT_OUTSIDE", outside)
			input, release, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = input.Close(); _ = release.Close() }()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			cmd := procexec.Command(ctx, os.Args[0], "-test.run=^TestReceiptChild$") // #nosec G204 -- this test binary
			cmd.Stdin = input
			receipts, done := make(chan string, 4), make(chan error, 1)
			go func() { _, err := outputWithReceipt(cmd, func(s string) { receipts <- s }); done <- err }()
			if mode == "new" {
				select {
				case state := <-receipts:
					if state != "posted" {
						t.Fatal(state)
					}
				case <-ctx.Done():
					t.Fatal("no posting receipt before answer")
				}
				select {
				case err := <-done:
					t.Fatalf("finished before release: %v", err)
				default:
				}
				if err := release.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if mode == "new" {
				if state := <-receipts; state != "dismissed" {
					t.Fatal(state)
				}
			} else {
				select {
				case state := <-receipts:
					t.Fatalf("old helper invented %q", state)
				default:
				}
			}
		})
	}
}
