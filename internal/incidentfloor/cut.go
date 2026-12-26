// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package incidentfloor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
)

const stoppedSourceMachineHint = "on the original computer, start the board once in ordinary mode with current Dibs, " +
	"stop it and take the receipt again; never do this on the copy because it would record the wrong computer"

// Cut records the stopped source independently of the copied directory. This
// is an operator-carried receipt, not evidence that the source was trustworthy.
type Cut struct {
	Version  int    `json:"version"`
	Board    string `json:"node_id"`
	Serial   uint64 `json:"serial"`
	Head     string `json:"ledger_head"`
	Snapshot string `json:"snapshot_sha256"`
	KeyID    string `json:"board_key_id"`
	Machine  string `json:"source_machine"`
}

// DecodeCut reads the expected source receipt. Require all its fields so a
// missing serial, head or machine does not accidentally mean a stated zero.
func DecodeCut(data []byte) (Cut, error) {
	var expected Cut
	if err := decode(data, &expected); err != nil {
		return Cut{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return Cut{}, err
	}
	for _, key := range []string{
		"version", "node_id", "serial", "ledger_head",
		"snapshot_sha256", "board_key_id", "source_machine",
	} {
		if len(fields[key]) == 0 || string(fields[key]) == "null" {
			return Cut{}, fmt.Errorf("stopped-source receipt must state %s", key)
		}
	}
	return expected, expected.validate()
}

func (c Cut) validate() error {
	if c.Version != 1 || c.Board == "" || len(c.Board) > 256 || strings.ContainsAny(c.Board, " \r\n\t\x00") ||
		c.Serial == math.MaxUint64 || !validHead(c.Serial, c.Head) || !hexDigest(c.KeyID, 64) {
		return errors.New("invalid stopped-source node, serial, ledger head or key identity")
	}
	if c.Snapshot != "none" && !hexDigest(c.Snapshot, 64) {
		return errors.New("stopped-source receipt needs the snapshot SHA-256 or explicit absence")
	}
	if !hexDigest(c.Machine, 32) {
		return fmt.Errorf("missing or invalid source_machine in the stopped-source cut; %s", stoppedSourceMachineHint)
	}
	return nil
}

func validHead(serial uint64, head string) bool {
	if serial == 0 {
		return head == ""
	}
	return hexDigest(head, 64)
}

func hexDigest(value string, size int) bool {
	if len(value) != size || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

type observedCut struct {
	Cut
	floor    *core.IncidentFloor
	previous string
	lastKind string
}

// InspectCut measures a stopped unnumbered board under the caller's writer
// lock. The source may be fenced, but must not be an unpromoted restored copy.
func InspectCut(dir string, limits core.Limits) (Cut, error) {
	cut, err := inspectLegacyCut(dir, limits)
	if err != nil {
		return Cut{}, err
	}
	if cut.Machine != machineid.Fingerprint() {
		return Cut{}, fmt.Errorf("this directory records a different serving computer; %s", stoppedSourceMachineHint)
	}
	return cut, nil
}

// CheckCustodyCut compares a destination copy to the signed original cut
// already carried by the operator. Only InspectCut can issue a receipt.
func CheckCustodyCut(dir string, limits core.Limits, expected Cut) error {
	observed, err := inspectLegacyCut(dir, limits)
	if err != nil {
		return err
	}
	if observed != expected {
		return errors.New("stopped copy does not match the signed original custody cut")
	}
	return nil
}

func inspectLegacyCut(dir string, limits core.Limits) (Cut, error) {
	if err := RequireMode(dir, false); err != nil {
		return Cut{}, fmt.Errorf("only a stopped legacy source can issue a conversion receipt: %w", err)
	}
	if err := requireAbsent(dir, "backup-restore.json", "relocation-pending.json"); err != nil {
		return Cut{}, fmt.Errorf("cannot measure a pending or restored copy for conversion: %w", err)
	}
	observed, err := observeCut(dir, limits, 0)
	if err != nil {
		return Cut{}, err
	}
	if observed.floor != nil {
		return Cut{}, errors.New("board already has an incident number; use signed custodian recovery if it has moved")
	}
	if err := observed.validate(); err != nil {
		return Cut{}, err
	}
	return observed.Cut, nil
}

func observeCut(dir string, limits core.Limits, expectedSerial uint64) (observedCut, error) {
	l, node, keyID, err := openBoard(dir)
	if err != nil {
		return observedCut{}, err
	}
	defer func() { _ = l.Close() }()
	snapshot, err := snapshotDigest(dir)
	if err != nil {
		return observedCut{}, err
	}
	machine, err := localtransport.ReadPrivateSingleFile(filepath.Join(dir, "machine"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return observedCut{}, fmt.Errorf("read recorded serving computer: %w", err)
	}
	var result observedCut
	var torn bool
	l.OnTornTail = func(int, int64) { torn = true }
	l.OnRecord = func(serial uint64, kind, head string) {
		result.lastKind = kind
		if serial == expectedSerial {
			result.previous = head
		}
	}
	state := core.NewState(node, limits)
	if _, err := l.Replay(state); err != nil {
		return observedCut{}, err
	}
	if torn {
		return observedCut{}, errors.New("stopped ledger has a partial final record; " +
			"verify or recover a copy before converting")
	}
	if a, ok := l.Anchor(); ok && a.Serial == expectedSerial {
		result.previous = a.Head
	}
	result.Cut = Cut{
		Version: 1, Board: node, Serial: state.Serial, Head: l.HeadHash(),
		Snapshot: snapshot, KeyID: keyID, Machine: strings.TrimSpace(string(machine)),
	}
	result.floor = state.IncidentFloor
	return result, nil
}

func snapshotDigest(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(ledger.SnapshotName)
	if errors.Is(err, os.ErrNotExist) {
		return "none", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("snapshot must be a regular file")
	}
	file, err := root.Open(ledger.SnapshotName)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}
