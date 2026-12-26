// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/incidentfloor"
)

func prepareDaemonDirectory(opts *daemonOpts) error {
	if err := incidentfloor.CheckRestoreStartup(*opts.dir); err != nil {
		return err
	}
	if err := prepareBoardDirectory(*opts.dir, *opts.check, *opts.relocate); err != nil {
		return err
	}
	return preflightRelocation(*opts.dir, *opts.check, *opts.relocate, *opts.requireIncidentFloor)
}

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

var errProtectedRelocation = errors.New(
	"protected startup cannot relocate without verified recovery; see docs/HUB-MOVE.md",
)

// Refuse a cold protected copy before even the writer lock file or host
// registry is created. Repeat the decision under the writer lock before
// relocation can bind the destination's host authority.
func preflightRelocation(dir string, check, relocate, protected bool) error {
	if check || !relocate {
		return nil
	}
	if protected {
		return errProtectedRelocation
	}
	return incidentfloor.CheckLegacyFenceRemoval(dir)
}

func prepareIncidentMode(dir string, limits core.Limits, protected, relocate bool) error {
	if protected && relocate {
		return errProtectedRelocation
	}
	if protected {
		return incidentfloor.Prepare(dir, limits)
	}
	if relocate {
		return incidentfloor.CheckLegacyFenceRemoval(dir)
	}
	return incidentfloor.RequireMode(dir, false)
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

// Enrollment requires a stopped board, so capture its status once while
// constructing the serving handler. Requests only read the captured values.
func reportIncidentProtection(next http.Handler, dir string, protected bool) http.Handler {
	mode, custody := "legacy", ""
	if protected {
		mode, custody = "protected", "unknown"
		enrolled, err := incidentfloor.CustodianEnrolled(dir)
		if err == nil {
			custody = "missing"
			if enrolled {
				custody = "enrolled"
			}
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The auth gate also forwards public liveness and self-authenticating
		// human routes. Expose protection and custody only on the board APIs.
		if r.URL.Path == "/mcp" || r.URL.Path == "/api/board" {
			w.Header().Set(incidentfloor.ModeHeader, mode)
			if custody != "" {
				w.Header().Set(incidentfloor.CustodyHeader, custody)
			}
		}
		next.ServeHTTP(w, r)
	})
}
