// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/privatelog"
)

// Metadata only: doctor never rotates, opens log contents, repairs permissions,
// follows a link or assumes that an unreadable service-account log is empty.
func (d *diagnosis) auditServiceLogSizes(dir string) {
	var total int64
	var sizes []string
	unknown := false
	for _, name := range append(privatelog.ServiceLogNames(), privatelog.BridgeLogNames()...) {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = localtransport.PrivateLog(path)
		}
		if err != nil {
			unknown = true
			sizes = append(sizes, name+"=UNKNOWN")
			continue
		}
		total += info.Size()
		sizes = append(sizes, fmt.Sprintf("%s=%d bytes", name, info.Size()))
	}
	if unknown {
		d.warn("service log sizes PARTIAL: "+strings.Join(sizes, ", "),
			"total UNKNOWN; inspect unreadable or unsafe logs as the service account without widening access")
	} else if len(sizes) > 0 {
		d.note(fmt.Sprintf("service log sizes: %s; total=%d bytes", strings.Join(sizes, ", "), total))
	}
}
