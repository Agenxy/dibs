// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package mailhistory_test

import (
	"os"
	"testing"

	"github.com/agenxy/dibs/internal/testexec"
)

func TestMain(m *testing.M) {
	os.Exit(testexec.WithHarnessHome(m.Run))
}
