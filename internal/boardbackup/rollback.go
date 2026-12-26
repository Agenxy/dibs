// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
)

// RollbackLoss describes retained op kinds and the part hidden by compaction
// or a verified serial gap. It contains no operation arguments.
type RollbackLoss struct {
	ByKind  map[string]uint64
	Unknown uint64
}

// FindUpgradeCut selects the most recent cut for node, or the explicitly
// named entry in this private cut store.
func FindUpgradeCut(store, node, name string) (string, UpgradeCut, error) {
	if err := localtransport.CheckDirectoryBoundary(store); err != nil {
		return "", UpgradeCut{}, err
	}
	if name != "" {
		if name != filepath.Base(name) || !strings.HasPrefix(name, "cut-") {
			return "", UpgradeCut{}, errors.New("rollback cut must name an entry in the private upgrade cut store")
		}
		dir := filepath.Join(store, name)
		cut, err := ReadUpgradeCut(dir)
		if err != nil {
			return "", UpgradeCut{}, err
		}
		if cut.Check.Cut.Node != node {
			return "", UpgradeCut{}, errors.New("selected rollback cut belongs to another board")
		}
		return dir, cut, nil
	}
	entries, err := os.ReadDir(store)
	if err != nil {
		return "", UpgradeCut{}, err
	}
	for _, entry := range slices.Backward(entries) {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "cut-") {
			continue
		}
		dir := filepath.Join(store, entry.Name())
		cut, err := ReadUpgradeCut(dir)
		if err != nil {
			return "", UpgradeCut{}, err
		}
		if cut.Check.Cut.Node == node {
			return dir, cut, nil
		}
	}
	return "", UpgradeCut{}, errors.New("no verified pre-upgrade cut for this board")
}

// ReadUpgradeCut checks the owner boundary and the cold fence on a retained cut.
func ReadUpgradeCut(dir string) (UpgradeCut, error) {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return UpgradeCut{}, err
	}
	var cut UpgradeCut
	if err := readSmallJSON(filepath.Join(dir, upgradeManifest), 64<<10, &cut); err != nil {
		return UpgradeCut{}, fmt.Errorf("read the pre-upgrade cut receipt: %w", err)
	}
	saved := cut.Check.Cut
	if saved.Version != 1 || saved.Node == "" || (saved.Serial != 0 || saved.Head != "") && !digestString(saved.Head) ||
		!hasValidCutPayload(cut) {
		return UpgradeCut{}, errors.New("invalid pre-upgrade cut receipt")
	}
	var guard restoreGuard
	if err := readSmallJSON(filepath.Join(dir, RestoreMarker), 16<<10, &guard); err != nil {
		return UpgradeCut{}, fmt.Errorf("read the retained cut's cold fence: %w", err)
	}
	if guard.State != "verified" || !sameReceiptCut(guard.Cut, receiptCut(saved)) {
		return UpgradeCut{}, errors.New("retained cut and its cold fence disagree")
	}
	return cut, nil
}

func hasValidCutPayload(cut UpgradeCut) bool {
	if cut.Previous == "" {
		return !cut.PreviousVerified && cut.PreviousID == "" && cut.PreviousCLI == ""
	}
	return digestString(cut.PreviousID) && digestString(cut.PreviousCLI)
}

func sameReceiptCut(a, b ReceiptCut) bool {
	return a.Node == b.Node && a.Serial == b.Serial && a.Head == b.Head && a.At.Equal(b.At)
}

func digestString(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32 && value == strings.ToLower(value)
}

// StageUpgradeRollback copies a verified cut into a new private directory
// supplied by the caller. The only copy retained by the last upgrade stays cold.
func StageUpgradeRollback(ctx context.Context, source, stage string, cut Manifest) error {
	receipt, err := ReadUpgradeCut(source)
	if err != nil {
		return err
	}
	if !sameReceiptCut(receiptCut(receipt.Check.Cut), receiptCut(cut)) {
		return errors.New("retained cut changed after selection")
	}
	if err := copyUpgradeState(ctx, source, stage, cut, true); err != nil {
		return err
	}
	return syncUpgradeStage(stage)
}

// SummarizeRollback compares the previewed current head with read-only replay.
func SummarizeRollback(dir string, saved, current Manifest) (RollbackLoss, error) {
	loss := RollbackLoss{ByKind: map[string]uint64{}}
	if current.Node != saved.Node || current.Serial < saved.Serial {
		return loss, errors.New("current board does not follow the selected cut")
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return loss, err
	}
	l, err := ledger.OpenReadOnly(filepath.Join(dir, ledgerName), current.Node, box)
	if err != nil {
		return loss, err
	}
	defer func() { _ = l.Close() }()
	var observed uint64
	var commonHead string
	var torn bool
	l.OnTornTail = func(_ int, _ int64) { torn = true }
	l.OnRecord = func(serial uint64, kind, head string) {
		switch {
		case serial == saved.Serial:
			commonHead = head
		case serial > saved.Serial:
			loss.ByKind[kind]++
			observed++
		}
	}
	state := core.NewState(current.Node, current.Limits)
	if _, err := l.Replay(state); err != nil {
		return loss, err
	}
	commonHead = rollbackCutHead(l, saved.Serial, current, commonHead)
	if commonHead != "" && commonHead != saved.Head {
		return loss, errors.New("retained history diverges from this cut")
	}
	total := current.Serial - saved.Serial
	if torn || state.Serial != current.Serial || l.HeadHash() != current.Head || observed > total {
		return loss, errors.New("board head changed during rollback preview; run the preview again")
	}
	loss.Unknown = total - observed
	return loss, nil
}

func rollbackCutHead(l *ledger.Ledger, wanted uint64, current Manifest, recorded string) string {
	if current.Serial == wanted {
		return current.Head
	}
	if anchor, ok := l.Anchor(); ok && anchor.Serial == wanted {
		return anchor.Head
	}
	return recorded
}

const quarantinedState = "quarantined"

// QuarantineUpgradeBoard fences the newer data copy before it leaves the
// active path. Older readers already respect the restore marker.
func QuarantineUpgradeBoard(dir string, cut Manifest) error {
	want := restoreGuard{State: quarantinedState, Cut: receiptCut(cut)}
	var saved restoreGuard
	err := readSmallJSON(filepath.Join(dir, RestoreMarker), 16<<10, &saved)
	if errors.Is(err, os.ErrNotExist) {
		return writeAtomicJSON(dir, RestoreMarker, want)
	}
	if err != nil || saved.State != want.State || !sameReceiptCut(saved.Cut, want.Cut) {
		return errors.New("board already carries a different restore fence")
	}
	return SyncDir(dir)
}

// UpgradeRollbackRoot is the one private quarantine beside the active board.
func UpgradeRollbackRoot(dir string) string {
	return filepath.Join(UpgradeStore(dir), "rollback")
}

// RecordQuarantinedBuild lets a newer candidate refuse itself on a restored
// board even when the installed CLI has rolled back to an earlier release.
func RecordQuarantinedBuild(dir, version string) error {
	root := UpgradeRollbackRoot(dir)
	const name = "quarantined-build"
	var old string
	err := readSmallJSON(filepath.Join(root, name), 1024, &old)
	if errors.Is(err, os.ErrNotExist) {
		return writeAtomicJSON(root, name, version)
	}
	if err != nil || old != version {
		return errors.New("quarantine already names a different build")
	}
	return SyncDir(root)
}

// CheckQuarantinedBuild also runs in daemon preflight, before the daemon can
// change the restored directory.
func CheckQuarantinedBuild(dir, version string) error {
	root := UpgradeRollbackRoot(dir)
	var replaced string
	err := readSmallJSON(filepath.Join(root, "quarantined-build"), 1024, &replaced)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || replaced == "" {
		return fmt.Errorf("cannot validate the rollback quarantine's build at %s", root)
	}
	if strings.TrimPrefix(replaced, "v") == strings.TrimPrefix(version, "v") {
		return fmt.Errorf("this build is quarantined at %s; choose another build", root)
	}
	return nil
}

// CheckRollbackStart protects the directory name even between the two renames.
func CheckRollbackStart(dir string) error {
	_, err := os.Lstat(filepath.Join(UpgradeRollbackRoot(dir), "switching"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("this board is in a rollback transaction; run dibs upgrade --resume-rollback")
}
