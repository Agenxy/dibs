// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package boardbackup

import "errors"

func publishRestore(_, _ string) error {
	return errors.New("publishing a staged board restore is supported on macOS and Linux")
}
