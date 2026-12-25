// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
)

// UpgradeCheckEnv extends dibd -check without changing its default human
// output or preventing older binaries from running their read-only check.
const UpgradeCheckEnv = "DIBS_UPGRADE_CHECK"

// UpgradeCheck is emitted by the candidate's read-only preflight.
type UpgradeCheck struct {
	Build   string   `json:"build"`
	Cut     Manifest `json:"cut"`
	Missing []string `json:"missing_reader_features"`
}

const upgradeManifest = "upgrade-cut.json"

// UpgradeCut pairs a stopped board with the retained software payload. The
// receipt describes where the payload lives and what was verified.
type UpgradeCut struct {
	Previous         string       `json:"previous_payload"`
	PreviousID       string       `json:"previous_daemon_sha256"`
	PreviousCLI      string       `json:"previous_cli_sha256"`
	PreviousVersion  string       `json:"previous_version,omitempty"`
	PreviousVerified bool         `json:"previous_verified"`
	Check            UpgradeCheck `json:"check"`
}

// UpgradeStore is a private sibling of the active data directory, so earlier
// software and data copies never become inputs to a later copy.
func UpgradeStore(dir string) string {
	return filepath.Join(filepath.Dir(dir), "."+filepath.Base(dir)+"-upgrade-cuts")
}

// UpgradePayloadCache holds one working payload independently of its install
// path. A published board cut embeds its own pair when using this cache.
func UpgradePayloadCache(dir string) string {
	return filepath.Join(UpgradeStore(dir), "last-payload")
}

// SaveUpgradeCut saves the exact stopped generation. The caller holds the
// board lock and verifies the prior daemon against the staged copy.
func SaveUpgradeCut(
	ctx context.Context, dir, store string, receipt UpgradeCut, verify func(string) error,
) (string, error) {
	if err := PrepareUpgradeStore(store); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(store, ".staging-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(stage) }()
	if err := stageUpgradeState(ctx, dir, stage, receipt.Check.Cut); err != nil {
		return "", err
	}
	if verify != nil {
		if err := verify(stage); err != nil {
			return "", fmt.Errorf("previous daemon could not verify the captured board: %w", err)
		}
		receipt.PreviousVerified = true
	}
	data, err := json.Marshal(receipt)
	if err != nil {
		return "", err
	}
	if err := writeNewFile(filepath.Join(stage, upgradeManifest), data); err != nil {
		return "", err
	}
	guard, err := json.Marshal(restoreGuard{State: "verified", Cut: receiptCut(receipt.Check.Cut)})
	if err != nil {
		return "", err
	}
	if err := writeNewFile(filepath.Join(stage, RestoreMarker), guard); err != nil {
		return "", err
	}
	if err := syncUpgradeStage(stage); err != nil {
		return "", err
	}
	name := "cut-" + time.Now().UTC().Format("20060102T150405.000000000") + "-" +
		strings.TrimPrefix(filepath.Base(stage), ".staging-")
	published := filepath.Join(store, name)
	if err := os.Rename(stage, published); err != nil {
		return "", err
	}
	return published, SyncDir(store)
}

// PrepareUpgradeStore checks the destination before the daemon is stopped.
func PrepareUpgradeStore(store string) error {
	if err := os.Mkdir(store, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := localtransport.CheckDirectoryBoundary(store); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(store))
}

// UpgradeStateBytes inspects names and file sizes only. It is an upper bound
// for a capture, since physical blob files can include unreferenced blobs.
func UpgradeStateBytes(dir string) (uint64, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	names, err := upgradeStateNames(root)
	if err != nil {
		return 0, err
	}
	var bytes uint64
	for _, name := range names {
		info, err := root.Lstat(name)
		if err != nil {
			return 0, err
		}
		if size := info.Size(); size >= 0 {
			bytes += uint64(size)
		}
	}
	err = fs.WalkDir(root.FS(), "blobs", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if size := info.Size(); info.Mode().IsRegular() && size >= 0 {
			bytes += uint64(size)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return bytes, err
}

func upgradeStateNames(root *os.Root) ([]string, error) {
	return upgradeStateInventory(root, false)
}

func upgradeStateInventory(root *os.Root, retained bool) ([]string, error) {
	names, err := inspectUpgradeNames(root, retained)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{ledgerName, "node_id", "key", "local.secret"} {
		if !slices.Contains(names, name) {
			return nil, fmt.Errorf("upgrade state is missing %s", name)
		}
	}
	return names, nil
}

// CheckUpgradeInventory reports every unclassified root entry using the same
// policy as capture, without requiring a board to have been initialized yet.
// It reads names and types only and never changes a live directory.
func CheckUpgradeInventory(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	_, err = inspectUpgradeNames(root, false)
	return err
}

// CheckLocalUpgradeInventory scopes doctor and install admission to directories
// holding a local board. A joined host's profile has no ledger to copy. Only an
// absent directory or ledger waives admission; lookup errors remain failures.
// Startup and candidate checks use the unconditional CheckUpgradeInventory.
func CheckLocalUpgradeInventory(dir string) error {
	_, err := LocalUpgradeInventory(dir)
	return err
}

// LocalUpgradeInventory reports whether a local ledger exists and checks its
// inventory with the same admission policy used by CheckLocalUpgradeInventory.
// Install retention uses this result too; missing profiles and joined-only
// profiles need neither a board copy nor prior software. Lookup errors refuse.
func LocalUpgradeInventory(dir string) (bool, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.Lstat(ledgerName); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("inspect local board ledger: %w", err)
	}
	_, err = inspectUpgradeNames(root, false)
	return true, err
}

func inspectUpgradeNames(root *os.Root, retained bool) ([]string, error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var names []string
	var problems []error
	for _, entry := range entries {
		name := entry.Name()
		if retained && (name == upgradeManifest || name == RestoreMarker || name == "payload") {
			continue
		}
		class, known := classification(name)
		switch {
		case class.kind == control, class.kind == ledgerFile, class.kind == filteredNonces,
			upgradeHostFile(name):
			if !entry.Type().IsRegular() {
				problems = append(problems, fmt.Errorf("upgrade state %q must be a regular file", name))
				continue
			}
			names = append(names, name)
		case known, oldLedgerArtifact(name):
			// Runtime files and old copies are outside the active board cut.
		default:
			problems = append(problems, fmt.Errorf("unclassified upgrade state at %q; "+
				"move it aside or use a verified offline board copy", name))
		}
	}
	return names, errors.Join(problems...)
}

func upgradeHostFile(name string) bool {
	switch name {
	case "host-human.key", "host.credential", "service.credential", "trusted-certs.pem",
		"human-relay.key", "human-relay.json",
		"backup-config.json", "backup-recipient.json", "backup-signing.key", "backup-status.json":
		return true
	default:
		return false
	}
}

func oldLedgerArtifact(name string) bool {
	return NumericTemp(name, ledgerName+".pre-") || NumericTemp(name, ledger.SnapshotName+".pre-")
}

func stageUpgradeState(ctx context.Context, dir, stage string, cut Manifest) error {
	return copyUpgradeState(ctx, dir, stage, cut, false)
}

func copyUpgradeState(ctx context.Context, dir, stage string, cut Manifest, retained bool) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	capture := Capture{root: root}
	defer capture.Close()
	names, err := upgradeStateInventory(root, retained)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := capture.openFile(name, true, false); err != nil {
			return err
		}
	}
	for _, file := range capture.files {
		if err := copyCaptured(ctx, stage, file); err != nil {
			return err
		}
	}
	state, box, err := ReplayUpgradeCut(stage, cut)
	if err != nil {
		return err
	}
	for id := range state.Blobs {
		if err := capture.stageBlob(ctx, stage, id); err != nil {
			return err
		}
	}
	if err := CheckBlobs(ctx, stage, box, state); err != nil {
		return err
	}
	return verifyUpgradeGeneration(root, names, capture.files, retained)
}

func verifyUpgradeGeneration(root *os.Root, names []string, files []archiveFile, retained bool) error {
	after, err := upgradeStateInventory(root, retained)
	if err != nil {
		return err
	}
	if !slices.Equal(names, after) {
		return errors.New("the board inventory changed during the upgrade copy")
	}
	for _, file := range files {
		info, err := root.Lstat(file.name)
		if err != nil || !os.SameFile(file.info, info) || info.Size() != file.size ||
			!info.ModTime().Equal(file.info.ModTime()) {
			return fmt.Errorf("board state %s changed during the upgrade copy", file.name)
		}
	}
	return nil
}

func syncUpgradeStage(stage string) error {
	var dirs []string
	err := filepath.WalkDir(stage, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("pre-upgrade copy contains a nonregular file at %s", path)
		}
		return SyncDir(path) // sync every regular file as well as its parent
	})
	if err != nil {
		return err
	}
	for _, dir := range slices.Backward(dirs) {
		if err := SyncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// PruneUpgradeCuts is called after a healthy cutover. Unrecognized directories
// and cuts for other nodes are left alone.
func PruneUpgradeCuts(store, node, latest string) error {
	if err := localtransport.CheckDirectoryBoundary(store); err != nil {
		return err
	}
	entries, err := os.ReadDir(store)
	if err != nil {
		return err
	}
	var cuts []string
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "cut-") {
			continue
		}
		dir := filepath.Join(store, entry.Name())
		if dir == latest {
			continue
		}
		var receipt UpgradeCut
		if readSmallJSON(filepath.Join(dir, upgradeManifest), 64<<10, &receipt) == nil &&
			receipt.Check.Cut.Node == node && receipt.Check.Cut.Version == 1 {
			cuts = append(cuts, dir)
		}
	}
	// Preserve the just-verified cut even if the wall clock moved backwards.
	for _, dir := range cuts[:max(0, len(cuts)-1)] {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return SyncDir(store)
}
