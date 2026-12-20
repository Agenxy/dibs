// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestDaemonWarnsAboutLocalClientVersions(t *testing.T) {
	home, path := t.TempDir(), t.TempDir()
	stale := filepath.Join(path, "dibs")
	const stamp = "-X github.com/agenxy/dibs/internal/build.Version=0.0.5"
	if out, err := procexec.Command(t.Context(), "go", "build", "-ldflags", stamp, "-o", stale, "../dibs").CombinedOutput(); err != nil {
		t.Fatalf("setup: build a stamped CLI: %v %s", err, out)
	}
	write := func(name, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, ".claude", "plugins", "installed_plugins.json"),
		`{"version":2,"plugins":{"dibs@dibs":[{"scope":"user","version":"0.0.9"}]}}`, 0o600)
	codex := filepath.Join(home, ".codex")
	write(filepath.Join(codex, "config.toml"), "[plugins.\"dibs@dibs\"]\nenabled = true\n", 0o600)
	write(filepath.Join(codex, "plugins", "cache", "dibs", "dibs", "0.0.9", ".mcp.json"),
		`{"mcpServers":{"dibs":{"command":"dibs"}}}`, 0o600)
	other := filepath.Join(path, "dibd")
	write(other, "not a Go executable", 0o700)
	dir := qShortDir(t)
	_, stop, logs := qStartBoardCaptured(t, dir,
		"HOME="+home, "CODEX_HOME="+codex, "PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DIBS_TEST_DAEMON_BUILD=0.0.19", "DIBS_NOTIFY=off")
	wants := []string{
		"Claude Code's Dibs plugin includes older versions (0.0.9)",
		"claude plugin marketplace update dibs", "claude plugin update dibs@dibs",
		"Codex's Dibs plugin does not have a verified current version root", "dibs codex-plugin install",
		stale + " is an older Dibs binary (0.0.5)",
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if strings.Contains(logs(), wants[len(wants)-1]) &&
			clientDriftNoticeInLedger(dir, wants[0], "claude plugin update dibs@dibs") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if !clientDriftNoticeInLedger(dir, wants[0], "claude plugin update dibs@dibs") {
		t.Fatal("the daemon did not post the outdated Claude plug-in notice and corrective command")
	}
	for _, want := range wants {
		if !strings.Contains(logs(), want) {
			t.Errorf("daemon startup omitted %q: %s", want, logs())
		}
	}
	if strings.Contains(logs(), other+" is an older Dibs binary") {
		t.Fatal("PATH inspection misidentified an unrelated executable as Dibs")
	}
}

// installClientDriftBannerRecorder stands in for the notifier in a daemon
// child, so a test can see whether production code TRIED to post a banner.
// The child is a test binary, which notify.Available refuses on its own; the
// recorder says yes instead, so only the daemon's own gate can stop the post.
func installClientDriftBannerRecorder() {
	record := os.Getenv("DIBS_TEST_DRIFT_BANNER_LOG")
	if record == "" {
		return
	}
	clientDriftNotificationAvailable = func() bool { return true }
	postClientDriftNotification = func(title, _, body string) error {
		f, err := os.OpenFile(record, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(title + "\n" + body + "\n")
		return errors.Join(err, f.Close())
	}
}

// A dibd that is not the installed macOS service must not put a client
// version banner on the person's screen. On 2026-12-20 a daemon started
// outside the service, carrying a newer stamp than the installed 0.0.34,
// told the person their 0.0.34 CLI was stale. The warning is still logged.
func TestOnlyTheInstalledServicePostsClientDriftBanners(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the banner gate is macOS-only; Linux keeps posting from any daemon")
	}
	path := t.TempDir()
	stale := filepath.Join(path, "dibs")
	const stamp = "-X github.com/agenxy/dibs/internal/build.Version=0.0.5"
	if out, err := procexec.Command(t.Context(), "go", "build", "-ldflags", stamp, "-o", stale, "../dibs").CombinedOutput(); err != nil {
		t.Fatalf("setup: build a stamped CLI: %v %s", err, out)
	}
	record := filepath.Join(t.TempDir(), "banners")
	_, stop, logs := qStartBoardCaptured(t, qShortDir(t),
		"PATH="+path+string(os.PathListSeparator)+os.Getenv("PATH"),
		"DIBS_TEST_DAEMON_BUILD=0.0.19", "DIBS_TEST_DRIFT_BANNER_LOG="+record)
	want := stale + " is an older Dibs binary (0.0.5)"
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !strings.Contains(logs(), want); {
		time.Sleep(10 * time.Millisecond)
	}
	// Give the monitor's post, which follows the log line, time to land.
	time.Sleep(200 * time.Millisecond)
	stop()
	if !strings.Contains(logs(), want) {
		t.Fatalf("setup: the daemon never observed the stale CLI, so the gate was not exercised: %s", logs())
	}
	if b, err := os.ReadFile(record); err == nil && len(b) > 0 {
		t.Fatalf("a non-service daemon posted a client version banner:\n%s", b)
	}
}

func TestClientDriftBannerDecision(t *testing.T) {
	for _, c := range []struct {
		goos    string
		service bool
		want    bool
	}{{"darwin", true, true}, {"darwin", false, false}, {"linux", false, true}, {"linux", true, true}} {
		if got := clientDriftBannerAllowed(c.goos, c.service); got != c.want {
			t.Errorf("clientDriftBannerAllowed(%q, %v) = %v, want %v", c.goos, c.service, got, c.want)
		}
	}
}
