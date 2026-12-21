// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package localtransport

import "errors"

func AuthorityFile(string) error { return errors.New(UnsupportedHint) }
