// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/localtransport"
)

const privateAuditConfigLimit = 1 << 20

// This is the audit's only content read: bounded operator configuration to
// discover an external TLS-key PATH. It must not call boardconfig.Load/Validate:
// their TLS validation reads the key/certificate contents. The normal doctor's
// separate configuration checks and the daemon's loader remain unchanged.
func privateAuditTLSKey(dir string) (string, error) {
	path := filepath.Join(dir, "dibs.toml")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", errors.New("cannot inspect configuration metadata")
	}
	if !localtransport.OwnedRegularFile(info) {
		return "", errors.New("configuration is not an owned regular file; links and special files are never opened")
	}
	if info.Size() > privateAuditConfigLimit {
		return "", errors.New("configuration exceeds the 1 MiB read limit; contents were not opened")
	}
	f, err := openPrivateAuditConfig(path, info)
	if err != nil {
		return "", errors.New("cannot open the verified configuration without following links")
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, privateAuditConfigLimit+1))
	if err != nil {
		return "", errors.New("cannot read the bounded configuration")
	}
	if len(body) > privateAuditConfigLimit {
		return "", errors.New("configuration grew beyond the 1 MiB read limit")
	}
	var cfg boardconfig.Config
	if _, err := toml.Decode(string(body), &cfg); err != nil {
		// A parser error may echo the operator's values. Never print it.
		return "", errors.New("cannot decode configuration; values withheld")
	}
	if cfg.TLSKey == "" {
		return "", nil
	}
	key, err := filepath.Abs(cfg.TLSKey)
	if err != nil {
		return "", errors.New("cannot resolve the configured TLS-key path")
	}
	return key, nil
}
