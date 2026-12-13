// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package machineid

import "os"

// platformID reads the systemd machine id, or the D-Bus one it replaced.
func platformID() string {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 { // #nosec G304 -- fixed system paths
			return string(b)
		}
	}
	return ""
}
