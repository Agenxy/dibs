// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/core"
)

func rekeyRequested(fs *flag.FlagSet) bool {
	requested := false
	fs.Visit(func(f *flag.Flag) {
		requested = requested || f.Name == "rekey-data" || f.Name == "incident"
	})
	return requested
}

func rekeyDataCommand(fs *flag.FlagSet, opts *daemonOpts) error {
	const usage = "use dibd -dir ABSOLUTE_STOPPED_BOARD -rekey-data ABSOLUTE_NEW_DIRECTORY -incident compromised-client"
	switch *opts.rekeyIncident {
	case "compromised-client":
	case "compromised-server":
		return errors.New("server compromise has no automated recovery; " +
			"isolate the server and follow docs/HUB-MOVE.md before attempting any restore")
	default:
		return fmt.Errorf("state which machine was compromised: %s; for a compromised server see docs/HUB-MOVE.md", usage)
	}
	var explicitSource bool
	var incompatible string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dir":
			explicitSource = true
		case "rekey-data", "incident":
		default:
			incompatible = f.Name
		}
	})
	if incompatible != "" {
		return fmt.Errorf("-%s cannot be combined with this offline operation; %s", incompatible, usage)
	}
	if !explicitSource || !filepath.IsAbs(*opts.dir) || !filepath.IsAbs(*opts.rekeyData) || fs.NArg() != 0 {
		return errors.New(usage)
	}
	source, target := filepath.Clean(*opts.dir), filepath.Clean(*opts.rekeyData)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return rekeyStoppedBoard(ctx, source, target)
}

func rekeyStoppedBoard(ctx context.Context, source, target string) error {
	if err := checkBoardServingMode(source, false); err != nil {
		return err
	}
	cfg, err := loadConfig(source)
	if err != nil {
		return fmt.Errorf("read the stopped board's replay settings: %w", err)
	}
	limits, err := applyLimits(cfg.Limits, core.DefaultLimits())
	if err != nil {
		return err
	}
	receipt, err := boardbackup.RekeyBoardData(ctx, source, target, limits)
	if err != nil {
		return err
	}
	fmt.Printf("Verified board %s at serial %d with %d retained attachments in %s.\n",
		receipt.Cut.Node, receipt.Cut.Serial, receipt.Blobs, target)
	fmt.Println("Replaced: board data key (ledger, snapshot if present, and retained attachments).")
	fmt.Println("Disabled in this cold copy: network listeners, fleet and guest TLS, local access, host enrollment, " +
		"invites, admin and human access, services, linked boards and backup signing. " +
		"No control credentials or setup files were copied.")
	fmt.Println("Not handled: agent tokens and recovery nonces, authority records inside the retained state, " +
		"and external certificates and backup custody. Finish incident recovery before promotion (docs/HUB-MOVE.md).")
	fmt.Println("Assume the attacker already read earlier messages. The new key only protects data from here forward.")
	return nil
}
