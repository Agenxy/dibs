// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/clocktrust"
	"github.com/agenxy/dibs/internal/ui"
)

func (d *diagnosis) checkBoardClock(dir string) {
	cfg, err := checkedBoardConfig(dir)
	if clocktrust.Trusted() || (err == nil && cfg.Clock.TrustsSystem()) {
		return
	}
	what := "before UTC is proven, timestamps count from the last board record and saved invites are refused"
	if err == nil && cfg.Join.Addr != "" {
		_, certErr := os.Lstat(filepath.Join(dir, boardconfig.JoinCertFile))
		_, keyErr := os.Lstat(filepath.Join(dir, boardconfig.JoinKeyFile))
		if errors.Is(certErr, os.ErrNotExist) && errors.Is(keyErr, os.ErrNotExist) {
			what += "; the unprovisioned joined listener waits for trusted UTC"
		}
	}
	fix := "inspect with timedatectl status, or set [clock] trust = \"system\" in dibs.toml " +
		"and restart if this host keeps accurate UTC"
	d.warns++
	d.checks = append(d.checks, doctorCheck{Level: "warning", What: what, Fix: fix})
	d.prose(ui.Warn(what + "; " + fix))
}
