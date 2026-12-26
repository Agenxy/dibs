// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package incidentfloor

import "errors"

func renameNew(_, _ string) error {
	return errors.New("protected startup is supported on macOS and Linux")
}
