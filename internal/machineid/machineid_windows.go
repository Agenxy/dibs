// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package machineid

import "golang.org/x/sys/windows/registry"

// platformID reads MachineGuid, which Windows sets at installation.
func platformID() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`,
		registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return ""
	}
	defer func() { _ = k.Close() }()
	v, _, err := k.GetStringValue("MachineGuid")
	if err != nil {
		return ""
	}
	return v
}
