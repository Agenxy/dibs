// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
)

// Build outputs are previews unless a distribution entry point opts in.
// HOME isolation is insufficient: even an SMAppService status read updates
// macOS's machine-visible bundle record (#869).
func bundleIdentity(out string) string {
	if flagValue("-production-identity", "false") == "true" {
		return "org.agenxy.dibs"
	}
	absolute, err := filepath.Abs(out)
	if err != nil {
		absolute = out
	}
	digest := sha256.Sum256([]byte(absolute))
	return fmt.Sprintf("org.agenxy.dibs.preview.%x", digest[:12])
}

// The source installer promotes its copied build output without compiling the
// notifier twice. Only explicit distribution steps select production identity.
func runDistributionMode() (bool, error) {
	if flagValue("-register-install", "false") == "true" {
		return true, registerInstalledBundle(flagValue("-o", "Dibs.app"))
	}
	if flagValue("-finalize-install", "false") == "true" {
		if flagValue("-production-identity", "false") != "true" {
			return true, fmt.Errorf("finalize-install requires an explicit production identity")
		}
		return true, finishBundle(flagValue("-o", "Dibs.app"), flagValue("-version", "0.0.0"))
	}
	if daemon := flagValue("-embed-daemon", ""); daemon != "" {
		return true, embedReleaseDaemon(flagValue("-o", "Dibs.app"), daemon, flagValue("-presence", "dibs-presence"))
	}
	return false, nil
}
