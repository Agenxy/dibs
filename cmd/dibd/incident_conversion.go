// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/hostidentity"
	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

func incidentConversionRequested(fs *flag.FlagSet) bool {
	requested := false
	fs.Visit(func(f *flag.Flag) {
		requested = requested || f.Name == "incident-cut" || f.Name == "convert-incident-floor"
	})
	return requested
}

func incidentConversionCommand(fs *flag.FlagSet, opts *daemonOpts) error {
	const usage = "use dibd -dir ABSOLUTE_STOPPED_BOARD -incident-cut or " +
		"dibd -dir ABSOLUTE_STOPPED_BOARD -convert-incident-floor SOURCE_RECEIPT [-relocate]"
	var explicitDir bool
	var unexpected string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dir":
			explicitDir = true
		case "incident-cut", "convert-incident-floor", "relocate":
		default:
			unexpected = f.Name
		}
	})
	if unexpected != "" {
		return fmt.Errorf("-%s cannot be combined with this offline command; %s", unexpected, usage)
	}
	if !explicitDir || !filepath.IsAbs(*opts.dir) || fs.NArg() != 0 ||
		*opts.incidentCut == (*opts.convertIncidentFloor != "") || (*opts.incidentCut && *opts.relocate) {
		return errors.New(usage)
	}
	dir := filepath.Clean(*opts.dir)
	unlock, limits, err := prepareConversionCut(dir)
	if err != nil {
		return err
	}
	defer unlock()
	if *opts.incidentCut {
		cut, err := incidentfloor.InspectCut(dir, limits)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "This receipt covers the ledger, snapshot, data key identity and serving computer. "+
			"Compare every other file separately on the stopped copy (docs/HUB-MOVE.md).")
		return json.NewEncoder(os.Stdout).Encode(cut)
	}
	return convertStoppedProfile(dir, *opts.convertIncidentFloor, limits, *opts.relocate)
}

func prepareConversionCut(dir string) (func(), core.Limits, error) {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return nil, core.Limits{}, err
	}
	unlock, err := boardbackup.LockStoppedBoard(dir)
	if err != nil {
		return nil, core.Limits{}, err
	}
	limits, err := conversionLimits(dir)
	if err != nil {
		unlock()
		return nil, core.Limits{}, err
	}
	return unlock, limits, nil
}

func conversionLimits(dir string) (core.Limits, error) {
	if err := boardbackup.CheckUpgradeInventory(dir); err != nil {
		return core.Limits{}, err
	}
	cfg, err := loadConfig(dir)
	if err != nil {
		return core.Limits{}, err
	}
	return applyLimits(cfg.Limits, core.DefaultLimits())
}

func convertStoppedProfile(dir, receipt string, limits core.Limits, relocate bool) error {
	if err := boardbackup.CheckRestoreStart(dir, false); err != nil {
		return fmt.Errorf("signed custodian recovery is required for restored or rekeyed copies: %w", err)
	}
	cut, err := readSourceCut(dir, receipt)
	if err != nil {
		return err
	}
	request := incidentfloor.Conversion{Cut: cut}
	var move func(incidentfloor.Conversion) error
	if relocate {
		host, err := conversionDestinationHost(dir, cut.Board)
		if err != nil {
			return err
		}
		request.TargetHost = host
		move = func(record incidentfloor.Conversion) error { return finishProtectedMove(dir, record) }
	}
	if err := incidentfloor.Convert(dir, limits, request, move); err != nil {
		return err
	}
	fmt.Printf("Protected incident floor 0 committed for board %s.\n", cut.Board)
	fmt.Println("Start this directory only with -require-incident-floor. Older dibd cannot open it.")
	fmt.Println("The source receipt did not check local.secret, admin.hash, TLS files, configuration or attachments.")
	return nil
}

func readSourceCut(dir, path string) (incidentfloor.Cut, error) {
	path = paths.Canonical(path)
	rel, err := filepath.Rel(paths.Canonical(dir), path)
	if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))) {
		return incidentfloor.Cut{}, errors.New("provide the independently carried source receipt outside the copied board")
	}
	before, err := os.Lstat(path)
	if err != nil {
		return incidentfloor.Cut{}, err
	}
	if !before.Mode().IsRegular() || before.Size() > 8<<10 {
		return incidentfloor.Cut{}, errors.New("source receipt must be a regular JSON file of at most 8 KiB")
	}
	file, err := os.Open(path) // #nosec G304 G703 -- explicit receipt path outside the board
	if err != nil {
		return incidentfloor.Cut{}, err
	}
	defer func() { _ = file.Close() }()
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		return incidentfloor.Cut{}, errors.New("source receipt changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(file, (8<<10)+1))
	if err != nil {
		return incidentfloor.Cut{}, err
	}
	return incidentfloor.DecodeCut(raw)
}

func conversionDestinationHost(dir, board string) (string, error) {
	host, _, err := freshRelocationHost(dir, board)
	if err != nil {
		return "", fmt.Errorf("%w. With Supgang stopped, bind under the destination Dibs service account: "+
			"dibs host bind --from <enrolled-destination-profile> while the old hub is reachable, "+
			"or dibs host bind --new-board <verified-stopped-copy> from an unused local profile", err)
	}
	return host, nil
}

func finishProtectedMove(dir string, record incidentfloor.Conversion) error {
	pending, err := readPendingRelocation(dir)
	if err != nil {
		return err
	}
	here, recorded := machineid.Fingerprint(), readTrimmed(filepath.Join(dir, machineFile))
	host, err := conversionDestinationHost(dir, record.Cut.Board)
	if err != nil {
		return err
	}
	if host != record.TargetHost {
		return errors.New("destination host authority no longer matches the pending protected conversion")
	}
	if pending == nil && recorded == here {
		if hostidentity.Retained(dir) != host {
			return errors.New("completed relocation placement does not match the verified destination host")
		}
		return nil // relocation already finished before the floor commit
	}
	if pending != nil && (pending.FromMachine != record.Cut.Machine || pending.TargetHost != record.TargetHost) {
		return errors.New("pending relocation does not match the protected conversion receipt")
	}
	place, err := prepareRelocation(dir, true, record.Cut.Board)
	if err != nil {
		return err
	}
	if err := place(); err != nil {
		return err
	}
	return finishRelocation(dir, record.TargetHost)
}
