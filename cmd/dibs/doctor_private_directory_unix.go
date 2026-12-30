// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

//go:build darwin || linux

package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"

	"golang.org/x/sys/unix"
)

// Hold each parent open while enumerating a bounded batch. A child replaced by
// a symlink between Lstat and open is refused, never traversed. Ancestor aliases
// of the initial profile spelling follow the existing localtransport contract.
func openPrivateAuditDirectory(parent *os.File, path string, expected os.FileInfo) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	var fd int
	var err error
	if parent == nil {
		fd, err = unix.Open(path, flags, 0)
	} else {
		// #nosec G115 -- a live OS file descriptor is representable as int.
		fd, err = unix.Openat(int(parent.Fd()), filepath.Base(path), flags, 0)
	}
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !os.SameFile(expected, info) {
		_ = f.Close()
		return nil, errors.New("private directory changed during metadata audit; inspect it and retry")
	}
	return f, nil
}

func openPrivateAuditConfig(path string, expected os.FileInfo) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	actual, err := f.Stat()
	if err != nil || !os.SameFile(expected, actual) || !localtransport.OwnedRegularFile(actual) ||
		actual.Size() > privateAuditConfigLimit {
		_ = f.Close()
		return nil, errors.New("configuration changed during its bounded metadata check")
	}
	return f, nil
}
