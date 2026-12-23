// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package blobstore

import "golang.org/x/sys/windows"

// FreeBytes measures the same filesystem that receives ciphertext staging.
func (s *Store) FreeBytes() (uint64, error) {
	return FreeBytesAt(s.blobsDir)
}

// FreeBytesAt measures the available capacity on the filesystem containing dir.
func FreeBytesAt(dir string) (uint64, error) {
	path, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var available uint64
	err = windows.GetDiskFreeSpaceEx(path, &available, nil, nil)
	return available, err
}
