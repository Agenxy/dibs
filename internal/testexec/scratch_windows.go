// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package testexec

import (
	"os"

	"golang.org/x/sys/windows"
)

func ownsScratch(path string, _ os.FileInfo) bool {
	owner, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false
	}
	sid, _, err := owner.Owner()
	if err != nil {
		return false
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && sid.Equals(user.User.Sid)
}

func removeScratch(base *os.Root, name string) error { return base.RemoveAll(name) }
