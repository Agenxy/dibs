// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package notify

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

// Real shipped Swift command decoder, with only the native posting boundary
// doubled at compile time. No window/input/reopen command enters the fixture.
func TestNativePassiveOutageNotice(t *testing.T) {
	ctx, cancel := testexec.BuildContext(t, time.Minute)
	defer cancel()
	dir := t.TempDir()
	contents := filepath.Join(dir, "PassiveFixture.app", "Contents")
	macos := filepath.Join(contents, "MacOS")
	if err := os.MkdirAll(macos, 0o700); err != nil {
		t.Fatal(err)
	}
	plist := `<?xml version="1.0"?><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>org.agenxy.dibs.passive-fixture</string><key>CFBundleExecutable</key><string>dibs-notify</string><key>CFBundlePackageType</key><string>APPL</string><key>LSUIElement</key><true/></dict></plist>`
	if err := os.WriteFile(filepath.Join(contents, "Info.plist"), []byte(plist), 0o600); err != nil {
		t.Fatal(err)
	}
	source := nativePromptSource(t)
	if out, err := procexec.Command(ctx, "swiftc", "-typecheck", source).CombinedOutput(); err != nil {
		t.Fatalf("production Swift typecheck: %v %s", err, out)
	}
	binary := filepath.Join(macos, "dibs-notify")
	if out, err := procexec.Command(ctx, "swiftc", "-D", "DIBS_BROKER_FIXTURE", "-o", binary, source).CombinedOutput(); err != nil {
		t.Fatalf("fixture Swift build: %v %s", err, out)
	}
	if out, err := procexec.Command(ctx, binary, "--broker-fixture-capability").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "broker-fixture-v1" {
		t.Fatal("safe fixture entry unavailable", string(out), err)
	}
	cmd := procexec.Command(ctx, binary, "--broker")
	cmd.Env = append(os.Environ(), "HOME="+dir, "DIBS_DIR="+dir, "DIBS_BROKER_FIXTURE_DIR="+dir)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close(); _ = cmd.Wait() }()
	decoder := json.NewDecoder(output)
	read := func(event, id string) brokerEvent {
		t.Helper()
		var frame brokerEvent
		if err := decoder.Decode(&frame); err != nil || frame.Event != event || frame.ID != id {
			t.Fatalf("native passive frame: %+v %v, want %s %s", frame, err, event, id)
		}
		return frame
	}
	write := func(frame map[string]any) {
		t.Helper()
		frame["v"] = 1
		if err := json.NewEncoder(input).Encode(frame); err != nil {
			t.Fatal(err)
		}
	}
	if ready := read("ready", ""); ready.SystemNotices != 1 {
		t.Fatal("shipped native capability missing", ready)
	}
	id := "dibs.system.outage." + strings.Repeat("a", 64)
	post := func() {
		write(map[string]any{"type": "post", "id": id, "title": OutageTitle, "excerpt": OutageBody})
		if frame := read("posted", id); frame.Receipt.InterruptionLevel != "active" {
			t.Fatal("ordinary system notice became priority", frame)
		}
	}
	post()
	for _, field := range []string{"buttons", "detail", "replyKind", "choices", "timeSensitive", "profile"} {
		write(map[string]any{"type": "post", "id": id, "title": OutageTitle, "excerpt": OutageBody, field: "not allowed"})
		read("failed", id)
	}
	write(map[string]any{"type": "withdraw-banner", "id": id})
	post() // ordered proof of cleanup, not a false OS-removal receipt
	write(map[string]any{"type": "withdraw-banner", "id": id})
}
