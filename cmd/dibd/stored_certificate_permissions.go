// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/boardconfig"
	"github.com/agenxy/dibs/internal/localtransport"
)

func tightenStoredCertificates(dir string) {
	if !localtransport.Supported() {
		return
	}
	names := []string{"tls-ca.pem", "tls-cert.pem", boardconfig.JoinCertFile, "guest-ca.pem", "trusted-certs.pem"}
	for _, name := range names {
		err := localtransport.TightenPrivateFile(filepath.Join(dir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("stored certificate permissions need review; file unchanged", "file", name, "err", err)
		}
	}
}
