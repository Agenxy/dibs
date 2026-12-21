// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"os"
	"strings"
	"testing"
)

func TestBuildIdentityIsIsolatedUnlessDistributionExplicitlySelectsIt(t *testing.T) {
	previous := os.Args
	t.Cleanup(func() { os.Args = previous })
	os.Args = []string{"appbundle"}
	first, second := bundleIdentity("/private/tmp/one/Dibs.app"), bundleIdentity("/private/tmp/two/Dibs.app")
	if !strings.HasPrefix(first, "org.agenxy.dibs.preview.") || first == second {
		t.Fatalf("scratch outputs share a production or preview record: %q %q", first, second)
	}
	os.Args = []string{"appbundle", "-production-identity", "true"}
	if got := bundleIdentity("/arbitrary/release/Dibs.app"); got != "org.agenxy.dibs" {
		t.Fatalf("explicit distribution identity = %q", got)
	}
}
