// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

func TestFinishRestoreKeepsProtectedAndDataOnlyCopiesCold(t *testing.T) {
	if !localtransport.Supported() {
		t.Skip("private local directory enforcement is unavailable")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv(machineid.EnvOverride, "protected-restore-fixture")
	for _, tc := range []struct {
		name, marker string
		protected    bool
		cleared      bool
		rollback     bool
	}{
		{"legacy", `{"state":"verified","cut":{"node":"fixture"}}`, false, true, false},
		{"protected", `{"state":"verified","cut":{"node":"fixture"}}`, true, false, false},
		{"data-only", `{"state":"rekeyed-data-only","cut":{"node":"fixture"}}`, false, false, false},
		{"rollback", `{"state":"quarantined","cut":{"node":"fixture"}}`, false, true, true},
		{"protected rollback", `{"state":"quarantined","cut":{"node":"fixture"}}`, true, false, true},
		{"data-only rollback", `{"state":"rekeyed-data-only","cut":{"node":"fixture"}}`, false, false, true},
		{"retained cut rollback", `{"state":"verified","cut":{"node":"fixture"}}`, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if !tc.protected {
				dir, _, _ = stoppedUpgradeFixture(t)
			}
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			unlock, err := paths.LockBoardDirectory(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer unlock()
			if tc.protected {
				if err := incidentfloor.Prepare(dir, core.DefaultLimits()); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, RestoreMarker)
			if err := writeNewFile(path, []byte(tc.marker)); err != nil {
				t.Fatal(err)
			}
			if tc.rollback {
				err = FinishRollback(dir, Manifest{Node: "fixture"})
			} else {
				err = FinishRestore(dir)
			}
			raw, readErr := os.ReadFile(path)
			if tc.cleared {
				if err != nil || !errors.Is(readErr, os.ErrNotExist) {
					t.Fatalf("legacy restore was not completed: %v, %v", err, readErr)
				}
			} else if err == nil || readErr != nil || !bytes.Equal(raw, []byte(tc.marker)) {
				t.Fatalf("protected or data-only marker was cleared or changed: %v, %v", err, readErr)
			}
		})
	}
}
