// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package notify

import (
	"context"
	"encoding/json"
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

func TestPublicOutageNoticeIsPassiveAndRequiresHelperCapability(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("native macOS helper discovery")
	}
	if os.Getenv("DIBS_TEST_OUTAGE_DRIVER") == "1" {
		self, err := os.Executable()
		if err == nil {
			self, err = filepath.EvalSymlinks(self)
		}
		if err != nil || helper() != filepath.Join(filepath.Dir(self), helperName) {
			t.Fatal("isolated installed helper discovery failed", self, err)
		}
		t.Setenv(silenceEnv, "")
		binding := strings.Repeat("a", 64)
		posted := false
		err = OutageBannerContext(t.Context(), binding, func(r ReceiptData) { posted = r.State == "posted" })
		capture := os.Getenv("DIBS_TEST_OUTAGE_CAPTURE")
		if os.Getenv("DIBS_TEST_LEGACY_BROKER") == "1" {
			if err == nil || posted || !strings.Contains(err.Error(), "does not support passive system notices") {
				t.Fatal("legacy helper silently accepted or hung on unsupported notice", posted, err)
			}
			if _, err := os.Lstat(capture); !os.IsNotExist(err) {
				t.Fatal("notice sent to incompatible helper", err)
			}
			return
		}
		if err != nil || !posted {
			t.Fatal("public typed notice did not reach the installed helper", posted, err)
		}
		body, err := os.ReadFile(capture)
		var frame brokerPost
		if err != nil || json.Unmarshal(body, &frame) != nil {
			t.Fatal("missing private frame capture", err)
		}
		if frame.ID != "dibs.system.outage."+binding || frame.Title != OutageTitle || frame.Excerpt != OutageBody ||
			len(frame.Detail) != 0 || len(frame.Buttons) != 0 || frame.ReplyKind != "" || frame.TimeSensitive {
			t.Fatalf("system notice acquired mail identity, reply/detail or focus semantics: %+v", frame)
		}
		if c := WithdrawOutage(binding); c.State != "requested" || !c.BestEffort {
			t.Fatal("recovery claimed removal or failed keyed cleanup", c)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := OutageBannerContext(ctx, binding, nil); err == nil {
			t.Fatal("cancelled lifetime permitted a post")
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"0", "1"} {
		t.Run("legacy="+legacy, func(t *testing.T) {
			dir := t.TempDir()
			// Reach intentionally refuses *.test images; this driver has only a
			// private OS double beside it, checked before that public probe.
			driver, helper := filepath.Join(dir, "outage-driver"), filepath.Join(dir, helperName)
			if err := os.MkdirAll(filepath.Dir(helper), 0o700); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{driver, helper} {
				content := image
				if path == helper {
					content = testexec.NativeFixtureImage(t)
				}
				if err := os.WriteFile(path, content, 0o700); err != nil {
					t.Fatal(err)
				}
				testexec.PrepareExecutable(t, exec.Command(path, "--dibs-test-prepare"))
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := procexec.Command(ctx, driver, "-test.run=^TestPublicOutageNoticeIsPassiveAndRequiresHelperCapability$")
			cmd.Env = append(os.Environ(), "DIBS_TEST_OUTAGE_DRIVER=1", "DIBS_TEST_RECEIPT_PUBLIC=1",
				"HOME="+dir, "DIBS_DIR="+dir, "DIBS_TEST_LEGACY_BROKER="+legacy,
				"DIBS_TEST_OUTAGE_CAPTURE="+filepath.Join(dir, "post.json"))
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("public outage adapter: %v\n%s", err, out)
			}
		})
	}
}
