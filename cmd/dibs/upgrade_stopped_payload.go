// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"path/filepath"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/ui"
)

func (p *plan) prepareStoppedPayloadCut() error {
	if !localtransport.Supported() {
		return errors.New("private paired copies are unavailable on this platform")
	}
	// This names the last build admitted to write this board. It may have
	// failed before listening, but older software must not be presumed safe.
	version, err := boardbackup.ServingBuild(p.dir)
	if err != nil {
		return err
	}
	if !provenPayloadVersion(version) || version == p.checked {
		return fmt.Errorf("no identifiable different previous admitted build (%q)", version)
	}
	previous, err := p.findPreviousPayload(buildInfo{Version: version})
	if err != nil {
		return err
	}
	if previous == "" {
		return fmt.Errorf("no retained software matches last admitted build %s", version)
	}
	if err := p.preparePairedReaderCut(previous, version); err != nil {
		return err
	}
	p.readerCut.offline = true
	p.startupReaderCut = false
	return nil
}

func (p *plan) preparePairedReaderCut(previous, version string) (failure error) {
	retain := !isRetainedUpgradePayload(p.dir, previous)
	store, err := p.planUpgradeCutStore(previous, retain)
	if err != nil {
		return fmt.Errorf("cannot plan the pre-upgrade copy; nothing was stopped: %w", err)
	}
	p.readerCut = &upgradeFenceCut{
		store: store, previous: previous, version: version, retainPayload: retain,
	}
	defer func() {
		if failure != nil {
			p.readerCut = nil
		}
	}()
	if p.readerCut.daemonID, err = upgradeDigest(filepath.Join(previous, "dibd")); err != nil {
		return err
	}
	if p.readerCut.cliID, err = upgradeDigest(filepath.Join(previous, "dibs")); err != nil {
		return err
	}
	if err := p.verifyPreviousAt(previous, p.dir); err != nil {
		return fmt.Errorf("retained previous build cannot verify the board; nothing was stopped: %w", err)
	}
	say("  a reader fence can change; saving a private board copy in %s", ui.Path(store))
	return nil
}

func (p *plan) fallbackStartupCut(reason error) {
	p.readerCut = nil
	p.startupReaderCut = true
	say("  retained previous software could not be used: %v", reason)
	say("  no daemon is serving; startup will save a verified board copy before writing reader requirements")
	say("  the previous build was not verified: automatic dibs upgrade --rollback is unavailable for that copy; " +
		"going back needs your own copy of the previous build and offline board restoration")
}
