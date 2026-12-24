// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func TestCanonicalPreviewReaderFenceSurvivesRawReplayAndCompaction(t *testing.T) {
	canonicalPreviewReaderFixture(t, "")
}

func TestCanonicalPreviewFeatureRefusesActualPredecessor(t *testing.T) {
	old := os.Getenv("DIBS_TEST_CANONICAL_PREVIEW_OLD_DAEMON")
	if old == "" {
		t.Skip("set DIBS_TEST_CANONICAL_PREVIEW_OLD_DAEMON to an unmodified pre-canonical-preview dibd")
	}
	canonicalPreviewReaderFixture(t, old)
}

func canonicalPreviewReaderFixture(t *testing.T, old string) {
	t.Helper()
	led, path := newLedger(t)
	dir := filepath.Dir(path)
	for name, body := range map[string]string{"node_id": "test", "local.secret": strings.Repeat("a", 64)} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := led.Close(); err != nil {
		t.Fatal(err)
	}
	if old != "" {
		actualFeatureReader(t, old, dir, path, core.FeatureCanonicalPreviewCollections, false)
	}
	writer, err := Open(path, "test", led.box)
	if err != nil {
		t.Fatal(err)
	}
	st := core.NewState("test", core.DefaultLimits())
	if _, err := writer.Replay(st); err != nil {
		t.Fatal("setup: actual writer replay", err)
	}
	marker := &core.Op{Kind: core.OpRequireV24Features, RequiredFeatures: []string{core.FeatureCanonicalPreviewCollections}}
	if err := st.Admit(marker); err != nil {
		t.Fatal("setup: writer format admission", err)
	}
	apply(t, st, writer, marker, t0)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if old != "" {
		actualFeatureReader(t, old, dir, path, core.FeatureCanonicalPreviewCollections, true)
	}
	for _, compact := range []bool{false, true} {
		reader, err := Open(path, "test", led.box)
		if err != nil {
			t.Fatal(err)
		}
		if compact {
			reader.KeepHistory(time.Hour)
			reader.clock = func() time.Time { return t0.Add(72 * time.Hour) }
		}
		replayed := core.NewState("test", core.DefaultLimits())
		if _, err := reader.Replay(replayed); err != nil || replayed.Serial != 1 ||
			!slices.Equal(replayed.RequiredFeatures, marker.RequiredFeatures) {
			t.Fatal("current reader lost canonical preview requirement", compact, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		if compact {
			header, exists, err := readSnapshotHeader(filepath.Join(dir, SnapshotName))
			if err != nil || !exists || !slices.Contains(header.Features, core.FeatureCanonicalPreviewCollections) {
				t.Fatal("actual compacted snapshot lost canonical format requirement", err)
			}
			if info, err := os.Stat(path); err != nil || info.Size() != 0 {
				t.Fatal("setup: actual compaction did not remove the ledger prefix", err)
			}
			if old != "" {
				actualFeatureReader(t, old, dir, path, core.FeatureCanonicalPreviewCollections, true)
			}
		}
	}
}
