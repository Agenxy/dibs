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
	previewReaderFixture(t, "", core.FeatureCanonicalPreviewCollections)
}

func TestCanonicalPreviewFeatureRefusesActualPredecessor(t *testing.T) {
	old := os.Getenv("DIBS_TEST_CANONICAL_PREVIEW_OLD_DAEMON")
	if old == "" {
		t.Skip("set DIBS_TEST_CANONICAL_PREVIEW_OLD_DAEMON to an unmodified pre-canonical-preview dibd")
	}
	previewReaderFixture(t, old, core.FeatureCanonicalPreviewCollections)
}

func TestSharedRecoveryReaderFenceSurvivesRawReplayAndCompaction(t *testing.T) {
	previewReaderFixture(t, "", core.FeatureSharedProcessRecovery)
}

func previewReaderFixture(t *testing.T, old, feature string) {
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
		actualFeatureReader(t, old, dir, path, feature, false)
	}
	writer, err := Open(path, "test", led.box)
	if err != nil {
		t.Fatal(err)
	}
	st := core.NewState("test", core.DefaultLimits())
	if _, err := writer.Replay(st); err != nil {
		t.Fatal("setup: actual writer replay", err)
	}
	marker := &core.Op{Kind: core.OpRequireV24Features, RequiredFeatures: []string{feature}}
	if err := st.Admit(marker); err != nil {
		t.Fatal("setup: writer format admission", err)
	}
	apply(t, st, writer, marker, t0)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if old != "" {
		actualFeatureReader(t, old, dir, path, feature, true)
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
			t.Fatal("current reader lost preview requirement", compact, err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		if compact {
			header, exists, err := readSnapshotHeader(filepath.Join(dir, SnapshotName))
			if err != nil || !exists || !slices.Contains(header.Features, feature) {
				t.Fatal("actual compacted snapshot lost preview requirement", err)
			}
			if info, err := os.Stat(path); err != nil || info.Size() != 0 {
				t.Fatal("setup: actual compaction did not remove the ledger prefix", err)
			}
			reopened, err := Open(path, "test", led.box)
			if err != nil {
				t.Fatal("current reader could not open compacted snapshot:", err)
			}
			restored := core.NewState("test", core.DefaultLimits())
			if _, err := reopened.Replay(restored); err != nil || restored.Serial != 1 ||
				!slices.Equal(restored.RequiredFeatures, marker.RequiredFeatures) {
				t.Fatal("current reader could not replay compacted snapshot:", err)
			}
			if err := reopened.Close(); err != nil {
				t.Fatal(err)
			}
			if old != "" {
				actualFeatureReader(t, old, dir, path, feature, true)
			}
		}
	}
}
