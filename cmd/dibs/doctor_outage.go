// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/bridgeoutage"
)

func (d *diagnosis) checkOutageReceipt(dir string) {
	record, err := bridgeoutage.Inspect(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return // no attempt history exists; do not create it as a diagnosis
	case err != nil:
		d.warn("local outage alert history is UNKNOWN; alerts are suppressed while this receipt is unreadable",
			"inspect "+filepath.Join(dir, bridgeoutage.StateFile)+" and its private boundary: "+err.Error()+
				". Preserve the receipt; removing it may repeat a notice for the same outage. Coordination continues")
	case record.Attempted:
		d.note("local outage notice was attempted for a recorded profile; OS acceptance and visibility are UNKNOWN")
	}
}
