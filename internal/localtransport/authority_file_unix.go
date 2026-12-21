// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package localtransport

import (
	"fmt"
	"os"
	"path/filepath"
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

// InspectProfileConfig reports whether an active, owner-controlled dibs.toml
// should have its read permissions tightened. The exception for mode 0644
// requires a private profile boundary and does not apply to stored secrets.
func InspectProfileConfig(dir string) (needsTightening bool, err error) {
	path := filepath.Join(dir, "dibs.toml")
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if err := singleOwnedFile(path, info, "profile configuration"); err != nil {
		return false, err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return false, fmt.Errorf("profile configuration %s is writable by group or others", path)
	}
	if err := checkAuthorityACL(path, info); err != nil {
		return false, err
	}
	if info.Mode().Perm()&0o077 == 0 {
		return false, nil
	}
	if err := CheckDirectoryBoundary(dir); err != nil {
		return false, err
	}
	return true, nil
}
