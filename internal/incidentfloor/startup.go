// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
)

const recoveryHint = "keep the board stopped and obtain the current incident record " +
	"from the backup-key custodian (docs/HUB-MOVE.md)"

// RequireMode prevents a protected board or an enrolled profile from entering
// legacy service. It doesn't create authority as a side effect.
func RequireMode(dir string, marked bool) error {
	if marked {
		return errors.New("this board requires -require-incident-floor in the daemon service settings")
	}
	store, err := ForProfile(dir)
	if errors.Is(err, errNoOutsideStore) || errors.Is(err, errStoreInsideBoard) {
		return nil // ordinary legacy startup does not require an incident store
	}
	if err != nil {
		return err
	}
	exists, err := store.Exists()
	if err != nil {
		return fmt.Errorf("check outside incident authority: %w", err)
	}
	if exists {
		return errors.New("this profile requires -require-incident-floor in the daemon service settings")
	}
	return nil
}

// Prepare verifies a protected board before serving. It may initialize a
// genuinely empty profile while the caller holds the board writer lock. It
// never provisions an existing board from data copied into that profile.
func Prepare(dir string, limits core.Limits) error {
	return prepare(dir, limits, func(string) {})
}

func prepare(dir string, limits core.Limits, checkpoint func(string)) error {
	if !localtransport.Supported() {
		return errors.New("protected startup is supported on macOS and Linux")
	}
	if err := rejectRestore(dir); err != nil {
		return err
	}
	store, err := ForProfile(dir)
	if err != nil {
		return err
	}
	exists, err := store.Exists()
	if err != nil {
		return err
	}
	if !exists {
		if err := emptyProfile(dir); err != nil {
			return fmt.Errorf("no outside incident record for this nonempty profile: %w; %s", err, recoveryHint)
		}
		rec, err := store.beginGenesis()
		if err != nil {
			return err
		}
		checkpoint("outside")
		return store.finishGenesis(dir, rec, limits, checkpoint)
	}
	rec, err := store.Load()
	if err != nil {
		return fmt.Errorf("cannot verify outside incident record: %w; %s", err, recoveryHint)
	}
	if rec.Phase == creating {
		return store.finishGenesis(dir, rec, limits, checkpoint)
	}
	state, keyID, err := readBoard(dir, limits)
	if err != nil {
		return err
	}
	return requireMatch(rec, state, keyID)
}

// Verify checks an existing protected board without starting, repairing or
// initializing it. It is also used by read-only upgrade preflight.
func Verify(dir string, state *core.State) error {
	if err := rejectRestore(dir); err != nil {
		return err
	}
	store, err := ForProfile(dir)
	if err != nil {
		return err
	}
	rec, err := store.Load()
	if err != nil {
		return fmt.Errorf("cannot verify outside incident record: %w; %s", err, recoveryHint)
	}
	id, err := readKeyID(dir)
	if err != nil {
		return err
	}
	return requireMatch(rec, state, id)
}

func requireMatch(rec Record, state *core.State, keyID string) error {
	if rec.Phase != ready {
		return fmt.Errorf("outside incident generation is not committed; %s", recoveryHint)
	}
	if state.IncidentFloor == nil || *state.IncidentFloor != rec.Floor ||
		state.NodeID != rec.Board || keyID != rec.KeyID {
		return fmt.Errorf("outside incident generation does not match the board or its key; %s", recoveryHint)
	}
	return nil
}

func rejectRestore(dir string) error {
	if err := requireAbsent(dir, "backup-restore.json", "relocation-pending.json", "relocated-hub.json"); err != nil {
		return fmt.Errorf("protected startup does not admit a restored or moved directory: %w; %s", err, recoveryHint)
	}
	return nil
}

func emptyProfile(dir string) error {
	return requireAbsent(dir,
		"ledger.jsonl", ledger.SnapshotName, "node_id", "key", "local.secret", "blobs",
		"backup-restore.json", "relocated-hub.json", "relocation-pending.json",
	)
}

func requireAbsent(dir string, names ...string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, name := range names {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s already exists or cannot be inspected", name)
		}
	}
	return nil
}

func (s Store) beginGenesis() (Record, error) {
	machine := machineid.Fingerprint()
	if machine == "" {
		return Record{}, errors.New("protected startup needs a stable server identity; " +
			"configure DIBS_MACHINE_ID in the service")
	}
	var entropy [20]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return Record{}, err
	}
	if err := s.initializeStore(); err != nil {
		return Record{}, err
	}
	rec := Record{
		Version: 1, Phase: creating, Profile: s.profile, Machine: machine,
		Board: hex.EncodeToString(entropy[:4]), Floor: core.IncidentFloor{Binding: hex.EncodeToString(entropy[4:])},
	}
	return rec, s.write(rec, false)
}

func (s Store) finishGenesis(dir string, rec Record, limits core.Limits, checkpoint func(string)) error {
	if err := requireAbsent(dir, ledger.SnapshotName); err != nil {
		return errors.New("protected genesis cannot continue beside an existing snapshot")
	}
	if err := ensureNode(dir, rec.Board); err != nil {
		return err
	}
	checkpoint("node")
	if err := ensureKey(dir); err != nil {
		return err
	}
	checkpoint("key")
	if err := ensureGenesisLedger(dir, rec, limits); err != nil {
		return err
	}
	checkpoint("ledger")
	state, keyID, err := readBoard(dir, limits)
	if err != nil {
		return err
	}
	if state.NodeID != rec.Board || state.Serial != 1 || state.IncidentFloor == nil || *state.IncidentFloor != rec.Floor {
		return errors.New("protected genesis does not match the pending initialization; keep the board stopped")
	}
	rec.Phase, rec.KeyID = ready, keyID
	if err := s.write(rec, true); err != nil {
		return err
	}
	checkpoint("committed")
	return nil
}

func ensureNode(dir, node string) error {
	old, err := localtransport.ReadPrivateSingleFile(filepath.Join(dir, "node_id"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return publishFile(dir, "node_id", []byte(node), false)
	case err != nil:
		return err
	case string(old) != node:
		return errors.New("node ID does not match the pending protected genesis")
	default:
		return nil
	}
}

func ensureKey(dir string) error {
	_, err := readKeyID(dir)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var key [32]byte
	defer clear(key[:])
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	return publishFile(dir, "key", key[:], false)
}

func ensureGenesisLedger(dir string, rec Record, limits core.Limits) error {
	path := filepath.Join(dir, "ledger.jsonl")
	// #nosec G703 -- the fixed ledger name in the checked daemon profile.
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return err
	}
	// Build the single genesis record privately so interruption cannot leave
	// a torn record at the authoritative path.
	temp, err := os.CreateTemp(dir, ".incident-floor-")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	// #nosec G703 -- only the generated private genesis file is removed.
	defer func() { _ = os.Remove(tempPath) }()
	if err := temp.Close(); err != nil {
		return err
	}
	log, err := ledger.Open(tempPath, rec.Board, box)
	if err != nil {
		return err
	}
	err = writeFloor(log, core.NewState(rec.Board, limits), rec.Floor)
	if err = errors.Join(err, log.Close()); err != nil {
		return err
	}
	if err := renameNew(tempPath, path); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func writeFloor(log *ledger.Ledger, state *core.State, floor core.IncidentFloor) error {
	op := &core.Op{Kind: core.OpRecordIncidentFloor, IncidentFloor: floor, IncidentOffline: true}
	return applyFloor(log, state, op, time.Now())
}

func applyFloor(log *ledger.Ledger, state *core.State, op *core.Op, now time.Time) error {
	if err := state.Admit(op); err != nil {
		return err
	}
	if _, _, err := state.Apply(op, now); err != nil {
		return err
	}
	return log.Append(state.Serial, now, op)
}

func readKeyID(dir string) (string, error) {
	key, err := localtransport.ReadPrivateSingleFile(filepath.Join(dir, "key"))
	if err != nil {
		return "", err
	}
	defer clear(key)
	if len(key) != 32 {
		return "", errors.New("board data key has the wrong size")
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte("dibs incident-floor board key v1\x00"))
	_, _ = digest.Write(key)
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func readBoard(dir string, limits core.Limits) (*core.State, string, error) {
	l, node, keyID, err := openBoard(dir)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = l.Close() }()
	state := core.NewState(node, limits)
	if _, err := l.Replay(state); err != nil {
		return nil, "", err
	}
	return state, keyID, nil
}

func openBoard(dir string) (*ledger.Ledger, string, string, error) {
	node, err := localtransport.ReadPrivateSingleFile(filepath.Join(dir, "node_id"))
	if err != nil {
		return nil, "", "", err
	}
	keyID, err := readKeyID(dir)
	if err != nil {
		return nil, "", "", err
	}
	box, err := ledger.LoadKey(filepath.Join(dir, "key"))
	if err != nil {
		return nil, "", "", err
	}
	l, err := ledger.OpenReadOnly(filepath.Join(dir, "ledger.jsonl"), string(node), box)
	return l, string(node), keyID, err
}
