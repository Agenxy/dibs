// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package localtransport

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// OpenPrivateLog tightens only a verified owned, unlinked regular log through
// its no-follow descriptor. It never follows links or strips an ACL.
func OpenPrivateLog(path string) (*os.File, error) {
	path = filepath.Clean(path)
	if err := CheckDir(filepath.Dir(path), false); err != nil {
		return nil, err
	}
	flags := unix.O_WRONLY | unix.O_APPEND | unix.O_CREAT | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	fd, err := unix.Open(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := singleOwnedFile(path, info, "log"); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := checkCredentialDescriptorACL(f); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func singleOwnedFile(path string, info os.FileInfo, kind string) error {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !OwnedRegularFile(info) || st.Nlink != 1 {
		return fmt.Errorf("%s %s must be this user's regular file with one link; inspect it, never repair a link", kind, path)
	}
	return nil
}

// PrivateLog is the read-only counterpart: it reports every condition that
// makes the normal log unusable without creating, opening for write or chmod.
func PrivateLog(path string) error {
	return PrivateSingleLinkFile(path)
}

// PrivateSingleLinkFile qualifies a stored derived receipt without reading or
// modifying it. A second hard link must not turn a receipt write into a write
// through an external alias.
func PrivateSingleLinkFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if err := singleOwnedFile(path, info, "log"); err != nil {
		return err
	}
	if info.Mode().Perm() != 0o600 {
		return fmt.Errorf("private stored file %s requires mode 0600", path)
	}
	return checkCredentialACL(path, info)
}
