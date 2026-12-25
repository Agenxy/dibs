// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const servingBuildFile = "serving-build.json"

// ServingBuild names the last build admitted to write this board, even if it
// failed before listening. It is not proof that the build served a request.
// Absence is normal for boards last opened by a build older than the boot guard.
func ServingBuild(dir string) (string, error) {
	var version string
	err := readSmallJSON(filepath.Join(dir, servingBuildFile), 1024, &version)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return version, err
}

// RecordServingBuild runs after any required cut has been published and
// before the admitted writer can change formats.
func RecordServingBuild(dir, version string) error {
	return writeAtomicJSON(dir, servingBuildFile, version)
}

// SaveStartupUpgradeCut reuses the CLI's capture when it already verified the
// exact stopped head. Otherwise it preserves that head for a direct boot,
// which has no previous daemon to query and performs no release downloads.
func SaveStartupUpgradeCut(ctx context.Context, dir, previous string, check UpgradeCheck) (string, error) {
	store := UpgradeStore(dir)
	if err := PrepareUpgradeStore(store); err != nil {
		return "", err
	}
	if existing, err := matchingStartupCut(ctx, store, check); err != nil || existing != "" {
		return existing, err
	}
	return SaveUpgradeCut(ctx, dir, store, UpgradeCut{Check: check, PreviousVersion: previous}, nil)
}

func matchingStartupCut(ctx context.Context, store string, check UpgradeCheck) (string, error) {
	entries, err := os.ReadDir(store)
	if err != nil {
		return "", err
	}
	for _, entry := range slices.Backward(entries) {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "cut-") {
			continue
		}
		path := filepath.Join(store, entry.Name())
		var saved UpgradeCut
		if err := readSmallJSON(filepath.Join(path, upgradeManifest), 64<<10, &saved); err != nil {
			continue
		}
		if saved.Check.Build != check.Build || saved.Check.Cut.Node != check.Cut.Node ||
			saved.Check.Cut.Serial != check.Cut.Serial || saved.Check.Cut.Head != check.Cut.Head {
			continue
		}
		if err := verifyStartupCut(ctx, path, saved.Check.Cut); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", nil
}

func verifyStartupCut(ctx context.Context, dir string, saved Manifest) error {
	var marker restoreGuard
	if err := readSmallJSON(filepath.Join(dir, RestoreMarker), 16<<10, &marker); err != nil {
		return err
	}
	if marker.State != "verified" || marker.Cut.Node != saved.Node || marker.Cut.Serial != saved.Serial ||
		marker.Cut.Head != saved.Head || !marker.Cut.At.Equal(saved.At) {
		return errors.New("the pre-upgrade copy does not carry its verified cold fence")
	}
	state, box, err := ReplayUpgradeCut(dir, saved)
	if err != nil {
		return err
	}
	return CheckBlobs(ctx, dir, box, state)
}
