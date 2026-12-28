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
	f, _, err := openPrivateFile(path, requireSingleLink)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

// OpenPrivateSingleFile applies ReadPrivateSingleFile's checks and returns the
// checked descriptor with its metadata. The caller closes it.
func OpenPrivateSingleFile(path string) (*os.File, os.FileInfo, error) {
	return openPrivateFile(path, true)
}

func openPrivateFile(path string, requireSingleLink bool) (*os.File, os.FileInfo, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := checkPrivateFile(path, f, requireSingleLink)
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, info, nil
}

func checkPrivateFile(path string, f *os.File, requireSingleLink bool) (os.FileInfo, error) {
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
	return info, checkCredentialDescriptorACL(f)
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

// OpenPrivateLock creates or opens exactly one owned, private, no-follow lock
// inode. Unlike log repair it never tightens an existing permissive file and
// never substitutes another path: either would change the lock's meaning.
func OpenPrivateLock(path string) (*os.File, error) {
	path = filepath.Clean(path)
	if err := CheckDirectoryBoundary(filepath.Dir(path)); err != nil {
		return nil, err
	}
	flags := unix.O_RDWR | unix.O_CREAT | unix.O_NOFOLLOW | unix.O_NONBLOCK | unix.O_CLOEXEC
	fd, err := unix.Open(path, flags, 0o600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err == nil {
		err = singleOwnedFile(path, info, "private lock")
	}
	if err == nil && info.Mode().Perm() != 0o600 {
		err = fmt.Errorf("private lock %s requires mode 0600; inspect it before explicit repair", path)
	}
	if err == nil {
		err = checkCredentialDescriptorACL(f)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
