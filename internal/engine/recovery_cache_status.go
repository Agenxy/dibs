// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"context"
	"slices"

	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/clientdrift"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/release"
)

// RecoveryCacheStatus is an inventory, never permission to edit a file.
// Count every retained seat, including archived/resumable rows hidden from
// the public board. No credential or session identity leaves this projection.
func (e *Engine) RecoveryCacheStatus(ctx context.Context, name string) (core.Result, error) {
	return e.query(ctx, func() core.Result {
		open, closed := 0, 0
		for _, agent := range e.state.Agents {
			if agent.Name != name && agent.ID != name && !slices.Contains(e.nameAliases.Names(e.state, agent.ID), name) {
				continue
			}
			if agent.Retired() {
				closed++
			} else {
				open++
			}
		}
		olderCount := e.recoveryOlderBridges()
		return core.Result{
			"node": e.state.NodeID, "name": name, "open_seats": open,
			"closed_seats": closed, "older_bridges": olderCount,
		}
	})
}

func (e *Engine) recoveryOlderBridges() *int {
	if clientdrift.VersionLabel(build.Version) == "" || !release.Comparable(build.Version) {
		return nil
	}
	older := 0
	known := false
	for _, row := range e.toolCatalogs {
		if !row.present {
			continue
		}
		if !release.Comparable(row.Build) {
			return nil
		}
		known = true
		if row.Behind {
			older++
		}
	}
	if !known {
		return nil
	}
	return &older
}
