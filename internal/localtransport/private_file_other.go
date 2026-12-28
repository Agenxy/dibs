// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build !darwin && !linux

package localtransport

import (
	"errors"
	"os"
)

// ReadPrivateFile retains the platform's existing TLS file access. No Unix
// ownership/mode/ACL qualification is claimed on this platform.
func ReadPrivateFile(path string) ([]byte, error) { return os.ReadFile(path) }
func TightenPrivateFile(string) error             { return errors.New(UnsupportedHint) }

// OpenPrivateLock is unavailable without supported no-follow metadata checks.
func OpenPrivateLock(string) (*os.File, error) { return nil, errors.New(UnsupportedHint) }

// ReadPrivateSingleFile is unavailable without private single-file checks.
func ReadPrivateSingleFile(string) ([]byte, error) { return nil, errors.New(UnsupportedHint) }

// OpenPrivateSingleFile is unavailable without private single-file checks.
func OpenPrivateSingleFile(string) (*os.File, os.FileInfo, error) {
	return nil, nil, errors.New(UnsupportedHint)
}
