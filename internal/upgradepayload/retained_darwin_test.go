// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package upgradepayload

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/testexec"
)

func TestRetainInstalledRepairsCacheMissingPairedApp(t *testing.T) {
	ctx, cancel := testexec.BuildContext(t, time.Minute)
	defer cancel()
	root := t.TempDir()
	board, installed := filepath.Join(root, "board"), filepath.Join(root, "installed")
	cache := boardbackup.UpgradePayloadCache(board)
	for _, dir := range []string{board, installed, cache} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := boardbackup.RecordServingBuild(board, "0.0.16"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dibs", "dibd"} {
		cmd := procexec.Command(ctx, "go", "build", "-ldflags=-X github.com/agenxy/dibs/internal/build.Version=0.0.16",
			"-o", filepath.Join(installed, name), "../../cmd/"+name)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("setup previous %s: %v %s", name, err, out)
		}
		if err := CopyExecutable(filepath.Join(installed, name), filepath.Join(cache, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Minimal inert Mach-O pairing fixture: no native CFBundleIdentifier,
	// notifier or service metadata exists, and no bundled process is executed.
	appDaemon := filepath.Join(installed, "Dibs.app", "Contents", "MacOS", "dibd")
	if err := os.MkdirAll(filepath.Dir(appDaemon), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CopyExecutable(filepath.Join(installed, "dibd"), appDaemon, 0o700); err != nil {
		t.Fatal(err)
	}
	if !Matches(installed, "0.0.16", true) || !Matches(cache, "0.0.16", false) || Matches(cache, "0.0.16", true) {
		t.Fatal("setup must have a complete installed pair and an app-less matching cache")
	}
	note, err := RetainInstalled(board, installed)
	if err != nil || !Matches(cache, "0.0.16", true) || strings.Contains(note, "already retained") {
		t.Fatalf("app-less cache won over the complete install: %q %v", note, err)
	}
	if err := CheckRecord(cache); err != nil {
		t.Fatal("new complete cache failed its damage record:", err)
	}
}
