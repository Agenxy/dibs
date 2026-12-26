// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/incidentfloor"
)

func prepareCheckedBoardStartup(dir string, cfg Config, opts *daemonOpts) (string, func() error, core.Limits, error) {
	var limits core.Limits
	if err := checkBoardServingMode(dir, *opts.relocate); err != nil {
		return "", nil, limits, err
	}
	limits, err := applyLimits(cfg.Limits, core.DefaultLimits())
	if err != nil {
		return "", nil, limits, fmt.Errorf("reading %s/dibs.toml: %w", dir, err)
	}
	if err := prepareIncidentMode(dir, limits, *opts.requireIncidentFloor, *opts.relocate); err != nil {
		return "", nil, limits, err
	}
	node, finish, err := prepareBoardStartup(dir, *opts.relocate)
	return node, finish, limits, err
}

func prepareIncidentMode(dir string, limits core.Limits, protected, relocate bool) error {
	if protected && relocate {
		return errors.New("protected startup cannot relocate without verified recovery; see docs/HUB-MOVE.md")
	}
	if protected {
		return incidentfloor.Prepare(dir, limits)
	}
	if relocate {
		if err := checkRelocatingRestore(dir); err != nil {
			return err
		}
	}
	return incidentfloor.RequireMode(dir, false)
}

// Check before startup creates any files, then again under the writer lock
// before replay. Restore completion also checks before removing the cold marker.
func checkRelocatingRestore(dir string) error {
	_, err := os.Lstat(filepath.Join(dir, boardbackup.RestoreMarker))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return incidentfloor.CheckLegacyFenceRemoval(dir)
}

func verifyIncidentMode(dir string, state *core.State, protected bool) error {
	if protected {
		return incidentfloor.Verify(dir, state)
	}
	if state.IncidentFloor != nil {
		return incidentfloor.RequireMode(dir, true)
	}
	return nil
}

// Read-only upgrade checks may verify protected boards without selecting a
// serving mode. They never create or advance an incident record.
func verifyIncidentPreflight(dir string, state *core.State, required bool) error {
	if required || state.IncidentFloor != nil {
		return incidentfloor.Verify(dir, state)
	}
	return incidentfloor.RequireMode(dir, false)
}

func reportIncidentProtection(next http.Handler, protected bool) http.Handler {
	mode := "legacy"
	if protected {
		mode = "protected"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(incidentfloor.ModeHeader, mode)
		next.ServeHTTP(w, r)
	})
}
