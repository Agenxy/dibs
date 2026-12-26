// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"testing"

	"github.com/agenxy/dibs/internal/privatelog"
)

func TestRotatedLogsAreDerivedAndLookalikesRemainUnknown(t *testing.T) {
	for _, name := range append(privatelog.ServiceLogNames(), ".dibd-log-rotation-12345", privatelog.RotationLockName) {
		class, ok := classification(name)
		if !ok || class.kind != omitted {
			t.Fatal("service-generated log would refuse an upgrade or enter a backup", name, class, ok)
		}
	}
	for _, name := range []string{"dibd.log.0", "dibd.log.4", "dibd.log.1.keep", ".dibd-log-rotation-not-a-temp"} {
		if class, ok := classification(name); ok {
			t.Fatal("operator lookalike silently classified as disposable", name, class)
		}
	}
}
