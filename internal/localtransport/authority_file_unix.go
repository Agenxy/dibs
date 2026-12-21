// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package localtransport

import (
	"fmt"
	"os"
)

// AuthorityFile permits historical public read access, but never another
// account's write authority. Use PrivateFile for newly published private state.
func AuthorityFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !OwnedRegularFile(info) || info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("authority file %s must be owned by this user and protected from other writers; "+
			"inspect its provenance", path)
	}
	return checkAuthorityACL(path, info)
}
