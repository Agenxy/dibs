// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/agenxy/dibs/internal/core"
)

// HasIncidentHistory examines the authenticated snapshot and verifies the
// ledger chain without applying operations under a different daemon's limits.
// Callers hold the stopped board's writer lock and refuse on read errors.
func HasIncidentHistory(path string, key *Box) (bool, error) {
	header, snap, present, err := readSnapshot(snapshotPath(path), key)
	if err != nil {
		return false, err
	}
	if present && (snap.IncidentFloor != nil || slices.Contains(header.Features, core.FeatureIncidentFloor)) {
		return true, nil
	}
	marked := false
	_, _, _, err = verifyLedgerRecords(path, func(raw []byte) error {
		if raw[len(raw)-1] != '\n' {
			return errors.New("stopped ledger has a partial final record")
		}
		var rec struct {
			Op *struct {
				Kind string `json:"kind"`
			} `json:"op"`
		}
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		if rec.Op == nil || rec.Op.Kind == "" {
			return errors.New("cannot determine the kind of a stopped ledger record")
		}
		marked = marked || rec.Op.Kind == core.OpRecordIncidentFloor
		return nil
	})
	return marked, err
}
