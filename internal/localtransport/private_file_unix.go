// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package localtransport

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// ReadPrivateFile validates and reads the same no-follow descriptor. Configured
// TLS keys can live outside the profile; a pathname check followed by ReadFile
// there would reopen an object another writer might have replaced.
func ReadPrivateFile(path string) ([]byte, error) {
	return readPrivateFile(path, false)
}

// ReadPrivateSingleFile also requires exactly one link to the credential.
func ReadPrivateSingleFile(path string) ([]byte, error) {
	return readPrivateFile(path, true)
}

func readPrivateFile(path string, requireSingleLink bool) ([]byte, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if err := privateFileInfo(path, info); err != nil {
		return nil, err
	}
	if requireSingleLink {
		if err := singleOwnedFile(path, info, "credential cache"); err != nil {
			return nil, err
		}
	}
	if err := checkCredentialDescriptorACL(f); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// TightenPrivateFile repairs read-only exposure of a known Dibs-owned file,
// never foreign write authority, an ACL, a link, or the file's contents.
func TightenPrivateFile(path string) error {
	path = filepath.Clean(path)
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if err := singleOwnedFile(path, info, "stored file"); err != nil {
		return err
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("stored file %s permits other writers; inspect provenance before repairing modes", path)
	}
	if err := checkCredentialDescriptorACL(f); err != nil {
		return err
	}
	return f.Chmod(0o600)
}
