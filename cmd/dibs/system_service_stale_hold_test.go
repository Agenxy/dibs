// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestSystemServiceStaleFileCannotHideLoadedBoard(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS system job observation")
	}
	for _, kind := range []string{"server", "backup"} {
		t.Run(kind, func(t *testing.T) {
			for _, state := range []string{"other", "third", "unknown", "malformed", "missing-dir", "matching", "absent"} {
				t.Run(state, func(t *testing.T) {
					p := systemServiceFixture(t)
					if kind == "backup" {
						if err := os.Remove(filepath.Join(systemLaunchDaemons, p.label()+".plist")); err != nil {
							t.Fatal(err)
						}
						p.backup, p.hour, p.minute = true, 3, 30
						p.program = filepath.Join(filepath.Dir(p.program), "dibs")
						if err := os.WriteFile(filepath.Join(systemLaunchDaemons, p.label()+".plist"), []byte(p.plist()), 0o600); err != nil {
							t.Fatal(err)
						}
					}
					selected := filepath.Join(filepath.Dir(p.dir), "board-b")
					t.Setenv("DIBS_DIR", selected)
					reader := readSystemServiceJob
					t.Cleanup(func() { readSystemServiceJob = reader })
					jobReads := 0
					readSystemServiceJob = func(label string, limit time.Duration) ([]byte, error) {
						if limit != 15*time.Second {
							t.Error("other-board guard did not use the mutation probe bound", limit)
						}
						if label != p.label() {
							return nil, errAppServiceNotLoaded
						}
						jobReads++
						if state == "absent" {
							return nil, errAppServiceNotLoaded
						}
						if state == "unknown" {
							return nil, context.DeadlineExceeded
						}
						if state == "malformed" {
							return []byte("launchctl returned an unfamiliar reply\n"), nil
						}
						loaded := p
						switch state {
						case "other":
							loaded.dir = selected
						case "third":
							loaded.dir = filepath.Join(filepath.Dir(p.dir), "board-c")
						}
						body := systemLoadedFixture(loaded)
						if state == "missing-dir" {
							body = []byte(strings.Replace(string(body), "\t\tDIBS_DIR => "+p.dir+"\n", "", 1))
						}
						return body, nil
					}
					if state == "matching" || state == "absent" {
						if err := refuseSystemServiceChange(selected, "control"); err != nil {
							t.Fatal("verified unrelated board was refused", err)
						}
						if jobReads != 1 {
							t.Fatal("unrelated-board control skipped the actual loaded-label observation", jobReads)
						}
						return
					}
					for _, args := range [][]string{
						{"stop"},
						{"upgrade"},
						{"upgrade", "--dry-run"},
						{"upgrade", "--fetch"},
						{"upgrade", "--rollback"},
						{"upgrade", "--resume-rollback"},
						{"upgrade", "--rollback", "--confirm-rollback=stale"},
						{"configure", "--service"},
						{"configure", "--service", "--remove"},
						{"backup", "schedule", "--install"},
					} {
						t.Run(strings.Join(args, " "), func(t *testing.T) {
							before := jobReads
							_, err := captureStdout(t, func() error { return runCLICommand(args) })
							if err == nil || !strings.Contains(err.Error(), "/bin/launchctl print system/"+p.label()) {
								t.Fatal("stale/unknown loaded job fell through the mutator", err)
							}
							if jobReads-before != 1 {
								t.Fatal("changing command did not make one exact loaded-label observation", jobReads-before)
							}
							for _, path := range []string{selected, os.Getenv("HOME")} {
								if _, err := os.Lstat(path); !os.IsNotExist(err) {
									t.Fatal("guard failure reached selected board or per-user state", path, err)
								}
							}
						})
					}
				})
			}
		})
	}
}
