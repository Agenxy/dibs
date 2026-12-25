// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Command installcheck checks upgrade-copy admission before task install can
// replace any payload, then optionally retains the last admitted writer's
// installed software. Retention failure warns but never blocks installation.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/upgradepayload"
)

func main() {
	installed := flag.String("retain-from", "", "retain the previous installed software before replacement")
	flag.Parse()
	selected, err := paths.SelectDir(false)
	var local bool
	if err == nil {
		local, err = boardbackup.LocalUpgradeInventory(selected.Dir)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "installcheck: %v; nothing was stopped or replaced\n", err)
		os.Exit(1)
	}
	if *installed != "" && local {
		note, err := upgradepayload.RetainInstalled(selected.Dir, *installed)
		if err != nil {
			fmt.Fprintf(os.Stderr, "installcheck: previous software not retained: %v; installation continues; "+
				"without a verified prior pair, any startup data-only cut cannot provide automatic software rollback\n", err)
		} else {
			fmt.Println("installcheck:", note)
		}
	}
}
