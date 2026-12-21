// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package privatelog

import (
	"errors"
	"os"
)

func redirect(*os.File) error {
	return errors.New("descriptor redirection unavailable on this platform")
}

func duplicate(*os.File) (*os.File, error) {
	return nil, errors.New("descriptor duplication unavailable on this platform")
}
