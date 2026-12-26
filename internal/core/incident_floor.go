// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"encoding/hex"
	"time"
)

// OpRecordIncidentFloor marks the board as requiring protected startup. An
// older reader refuses this op. Compaction keeps the same reader boundary.
const OpRecordIncidentFloor = "record_incident_floor"

// FeatureIncidentFloor is the snapshot reader requirement for protected boards.
const FeatureIncidentFloor = "incident-floor/v1"

// IncidentFloor is the durable half of protected startup. The independently
// stored authority must match the exact board, generation and binding.
type IncidentFloor struct {
	Number  uint64 `json:"number"`
	Binding string `json:"binding"`
}

func (s *State) admitIncidentFloor(op *Op) error {
	floor := op.IncidentFloor
	if !op.IncidentOffline || len(floor.Binding) != 32 {
		return errf("E_INCIDENT_FLOOR", "initialize or recover the stopped board in protected mode",
			"incident floor can only be recorded by the offline startup transaction")
	}
	if _, err := hex.DecodeString(floor.Binding); err != nil {
		return errf("E_INCIDENT_FLOOR", "initialize or recover the stopped board in protected mode",
			"invalid incident binding")
	}
	if s.IncidentFloor != nil && floor.Number <= s.IncidentFloor.Number {
		return errf("E_INCIDENT_FLOOR", "recover with an incident number above the current floor",
			"incident numbers cannot be reused or lowered")
	}
	return nil
}

func (s *State) applyIncidentFloor(op *Op, now time.Time) (Result, []Event, error) {
	floor := op.IncidentFloor
	s.IncidentFloor = &floor
	events := []Event{}
	s.finish(&events, now)
	return Result{"ok": true}, events, nil
}
