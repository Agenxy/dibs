// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"syscall"
	"time"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/ledger"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

// The daemon can be restarted directly by the supervisor after package
// replacement. Its lifetime board lock is already held here. Replay without
// compaction first so no new snapshot header or engine boot op precedes a cut.
func prepareUpgradeStartup(dir, node string, led *ledger.Ledger, limits core.Limits) (string, error) {
	if !localtransport.Supported() {
		return "", nil
	}
	previous, err := boardbackup.ServingBuild(dir)
	if err != nil || previous == build.Version {
		return "", err
	}
	observe := led.OnEvents
	led.OnEvents = nil
	defer func() { led.OnEvents = observe }()
	state := core.NewState(node, limits)
	if _, err := led.Replay(state); err != nil {
		return "", startupReplayFailure(dir, err)
	}
	check := boardbackup.UpgradeCheck{
		Build: build.Version, Missing: led.MissingReaderFeatures(state),
		Cut: boardbackup.Manifest{
			Version: 1, Node: node, At: time.Now().UTC(), Serial: state.Serial, Head: led.HeadHash(), Limits: limits,
		},
	}
	if err := boardbackup.CheckRestoreCut(dir, node, state.Serial, led.HeadHash()); err != nil {
		return "", err
	}
	saved, err := protectStartupCut(dir, previous, check)
	if err != nil {
		return "", startupCutFailure(err)
	}
	return saved, boardbackup.RecordServingBuild(dir, build.Version)
}

func startupCutFailure(err error) error {
	hint := "correct the copy error, then start dibd again"
	switch {
	case errors.Is(err, syscall.ENOSPC):
		hint = "free disk space on the board's volume, then start dibd again"
	case errors.Is(err, context.DeadlineExceeded):
		hint = "the copy reached its five-minute limit. Free disk space if needed, " +
			"let other disk-intensive work finish, then start dibd again"
	}
	return fmt.Errorf("could not protect this board before writing reader requirements: %w; %s", err, hint)
}

func startupReplayFailure(dir string, err error) error {
	return fmt.Errorf("%w\n\n"+
		"  This board cannot be rebuilt from its own ledger: one record will not\n"+
		"  apply, so every record after it describes a board that no longer follows.\n"+
		"  The ledger file is intact and nothing has been changed.\n\n"+
		"  See what is there:      dibs verify %s\n"+
		"  Recover the board:      dibs admin repair-ledger\n"+
		"                          (keeps every record up to the last one that\n"+
		"                          applies, archives the original beside it, and\n"+
		"                          shows you what it would discard before doing it)",
		err, filepath.Join(dir, "ledger.jsonl"))
}

func protectStartupCut(dir, previous string, check boardbackup.UpgradeCheck) (string, error) {
	if check.Cut.Serial == 0 || len(check.Missing) == 0 {
		return "", nil
	}
	release, err := paths.LockNonceScope(filepath.Join(dir, "harness-nonces.json"))
	if err != nil {
		return "", err
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	saved, err := boardbackup.SaveStartupUpgradeCut(ctx, dir, previous, check)
	if err == nil {
		slog.Info("verified pre-upgrade board copy", "path", saved, "serial", check.Cut.Serial)
	}
	return saved, err
}

func pruneStartupUpgradeCuts(dir, node, latest string, cfg boardconfig.ClockConfig) {
	if latest == "" || !configuredClockTrust(cfg) {
		return
	}
	if err := boardbackup.PruneUpgradeCuts(boardbackup.UpgradeStore(dir), node, latest); err != nil {
		slog.Warn("could not prune previous pre-upgrade copies", "err", fmt.Errorf("startup cut: %w", err))
	}
}
