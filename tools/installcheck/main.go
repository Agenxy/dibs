// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Command installcheck checks upgrade-copy admission before task install can
// replace any payload. It reads only the selected board's names and file types.
package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/paths"
)

func main() {
	selected, err := paths.SelectDir(false)
	if err == nil {
		err = boardbackup.CheckUpgradeInventory(selected.Dir)
		if errors.Is(err, os.ErrNotExist) {
			err = nil // first install; no existing board to preserve
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "installcheck: %v; nothing was stopped or replaced\n", err)
		os.Exit(1)
	}
}
