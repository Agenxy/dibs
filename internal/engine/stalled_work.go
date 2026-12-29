// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"maps"
	"slices"
	"time"

	"github.com/agenxy/dibs/internal/core"
)

func (e *Engine) noticeCoordinator(worker, observer string) string {
	human, reporter := e.humanRowLocked(), e.dibsRowLocked()
	if observer != worker && observer != human && observer != reporter {
		if row := e.state.Agents[observer]; row != nil && row.IsCoordinator() {
			return observer
		}
	}
	live, dormant := e.coordinatorsByLiveness(worker, human, reporter)
	if live != "" {
		return live
	}
	return dormant
}

type stalledWork struct {
	slots    []core.Slot
	requests map[uint64]int64 // request serial to seconds since recipient activity
}

func (w stalledWork) requestSerials() []uint64 {
	return slices.Sorted(maps.Keys(w.requests))
}

func (e *Engine) stalledWorkAt(worker *core.Agent, obligations []*core.Message, now time.Time) stalledWork {
	var work stalledWork
	for _, slot := range openOf(workSlots(worker, obligations, false)) {
		if at, request := e.workSlotAgeSource(worker, slot); !at.IsZero() && now.Sub(at) >= workingWithin {
			work.slots = append(work.slots, slot)
			if request != 0 {
				if work.requests == nil {
					work.requests = make(map[uint64]int64)
				}
				work.requests[request] = declarationAge(at, now)
			}
		}
	}
	return work
}
