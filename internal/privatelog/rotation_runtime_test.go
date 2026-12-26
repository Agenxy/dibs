// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package privatelog

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/agenxy/dibs/internal/procexec"
)

func TestRotationRebindsRawStreamsAndIndependentCrashSink(t *testing.T) {
	if action := os.Getenv("DIBS_ROTATION_RUNTIME_CHILD"); action != "" {
		rotationChild(t, action)
		return
	}
	for _, action := range []string{"streams", "crash", "burst"} {
		t.Run(action, func(t *testing.T) {
			dir := privateLogDirectory(t)
			cmd := procexec.Command(t.Context(), os.Args[0], "-test.run=^TestRotationRebindsRawStreamsAndIndependentCrashSink$")
			cmd.Env = append(os.Environ(), "DIBS_ROTATION_RUNTIME_CHILD="+action, "DIBS_LOG_ROTATION_DIR="+dir, "GOTRACEBACK=single")
			out, err := cmd.CombinedOutput()
			if (err != nil) != (action == "crash") {
				t.Fatalf("child %s: %v: %s", action, err, out)
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != RetainedFiles+2 {
				t.Fatalf("retention: files=%v error=%v", files, err)
			}
			for i, name := range ServiceLogNames() {
				path := filepath.Join(dir, name)
				info, err := os.Lstat(path)
				if err != nil || info.Mode().Perm() != 0o600 {
					t.Fatalf("private retained file %s: %v", name, err)
				}
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if i == 0 {
					for _, marker := range []string{"raw-stdout-after", "raw-stderr-after", "settled"} {
						if !bytes.Contains(b, []byte(marker)) {
							t.Fatalf("current file missing %s: %q", marker, b)
						}
					}
					if action == "crash" && !bytes.Contains(b, []byte("rotation-crash-marker")) {
						t.Fatal("crash missing from current file")
					}
					if action != "crash" && len(b) > 1024+1025 {
						t.Fatal("settled file exceeds threshold plus largest write", len(b))
					}
				} else if bytes.Contains(b, []byte("rotation-crash-marker")) || bytes.Contains(b, []byte("raw-stdout-after")) {
					t.Fatal("a raw or independently duplicated crash descriptor still targets an old archive", name)
				}
			}
		})
	}
}

func rotationChild(t *testing.T, action string) {
	t.Helper()
	rotationThreshold = "1024"
	Configure(os.Getenv("DIBS_LOG_ROTATION_DIR"), "dibd.log")
	var wg sync.WaitGroup
	writers := 1
	if action == "burst" {
		writers = 8
	}
	for range writers {
		wg.Go(func() {
			for range 20 {
				if _, err := Writer().Write([]byte(strings.Repeat("x", 511) + "\n")); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	// Force a final rotation before the raw-stream and crash assertions. A
	// marker in the new file alone cannot catch a stale crash duplicate: fd2
	// would put one crash copy there even if SetCrashOutput were not updated.
	if _, err := os.Stdout.WriteString(strings.Repeat("z", 1025)); err != nil {
		t.Fatal(err)
	}
	if _, err := Writer().Write([]byte("rotate-now\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stdout.WriteString("raw-stdout-after\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stderr.WriteString("raw-stderr-after\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := Writer().Write([]byte("settled\n")); err != nil {
		t.Fatal(err)
	}
	if action == "crash" {
		// fd2 alone would hide an omitted SetCrashOutput call. Disable it in
		// this disposable child: only the independent runtime duplicate can
		// now preserve the crash in the current log.
		if err := os.Stderr.Close(); err != nil {
			t.Fatal(err)
		}
		panic("rotation-crash-marker")
	}
}
