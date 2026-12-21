// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package localtransport

import (
	"errors"
	"os"
)

func OpenPrivateLog(string) (*os.File, error) { return nil, errors.New(UnsupportedHint) }
func PrivateLog(string) error                 { return errors.New(UnsupportedHint) }

func PrivateSingleLinkFile(string) error { return errors.New(UnsupportedHint) }
