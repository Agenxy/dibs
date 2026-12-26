// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/incidentfloor"
	"github.com/agenxy/dibs/internal/localtransport"
)

// VerifiedRestoredArchive reads and authenticates the receipt recorded during
// extraction. Callers also verify the complete cold image.
func VerifiedRestoredArchive(dir, signer string) (incidentfloor.Archive, error) {
	var guard restoreGuard
	if err := readSmallJSON(filepath.Join(dir, RestoreMarker), 16<<10, &guard); err != nil {
		return incidentfloor.Archive{}, err
	}
	if guard.State != "verified" || guard.Receipt == nil {
		return incidentfloor.Archive{}, errors.New("extract a fresh verified backup before requesting protected restore")
	}
	cut := guard.Receipt.Cut
	if guard.Cut.Node != cut.Node || guard.Cut.Serial != cut.Serial || guard.Cut.Head != cut.Head ||
		!guard.Cut.At.Equal(cut.At) {
		return incidentfloor.Archive{}, errors.New("cold restore marker and signed archive receipt disagree")
	}
	if err := VerifyReceipt(*guard.Receipt, signer); err != nil {
		return incidentfloor.Archive{}, err
	}
	return ArchiveIdentity(*guard.Receipt), nil
}

// ArchiveIdentity is the public archive digest and replay cut recorded by custody.
func ArchiveIdentity(receipt Receipt) incidentfloor.Archive {
	return incidentfloor.Archive{
		Digest: receipt.SHA256, Board: receipt.Cut.Node, Serial: receipt.Cut.Serial,
		Head: receipt.Cut.Head, At: receipt.Cut.At.UTC(),
	}
}

// RestoreImageDigest binds every directory and regular file (name, private
// mode and contents). The root writer lock is intentionally excluded because
// taking it only changes process ownership, never the image.
func RestoreImageDigest(dir string) (string, error) {
	return scanRestoreImage(dir, nil)
}

// CopyRestoreImage builds a private working copy in an empty directory. It
// hashes the bytes it copied in the same order as RestoreImageDigest.
func CopyRestoreImage(source, dest string) (string, error) {
	if err := localtransport.CheckDirectoryBoundary(dest); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	digest, err := scanRestoreImage(source, root)
	if err != nil {
		return "", err
	}
	return digest, syncRestoreDirectories(dest)
}

func scanRestoreImage(dir string, dest *os.Root) (string, error) {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return "", err
	}
	if err := CheckUpgradeInventory(dir); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	digest := sha256.New()
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || name == "." || name == "lock" {
			return err
		}
		return recordImageEntry(root, dest, digest, name, entry)
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func recordImageEntry(src, dest *os.Root, digest io.Writer, name string, entry fs.DirEntry) error {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	mode := info.Mode()
	if (!mode.IsDir() && !mode.IsRegular()) || mode.Perm()&0o077 != 0 {
		return fmt.Errorf("restore image must contain only private directories and regular files: %s", name)
	}
	var size int64
	if mode.IsRegular() {
		size = info.Size()
	}
	if err := json.NewEncoder(digest).Encode(struct {
		Path string
		Mode fs.FileMode
		Size int64
	}{name, mode, size}); err != nil {
		return err
	}
	if mode.IsDir() {
		if dest != nil {
			return dest.Mkdir(name, mode.Perm())
		}
		return nil
	}
	return recordImageFile(src, dest, digest, name, size, mode.Perm())
}

func recordImageFile(src, dest *os.Root, digest io.Writer, name string, size int64, mode fs.FileMode) error {
	file, info, err := openRegular(src, name)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if info.Size() != size || info.Mode().Perm() != mode {
		return fmt.Errorf("restore image changed during inspection: %s", name)
	}
	if dest == nil {
		return copyImageBytes(digest, file, size, name)
	}
	copyFile, err := dest.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	err = copyImageBytes(io.MultiWriter(digest, copyFile), file, size, name)
	if err == nil {
		err = copyFile.Sync()
	}
	return errors.Join(err, copyFile.Close())
}

func copyImageBytes(dest io.Writer, src io.Reader, size int64, name string) error {
	n, err := io.Copy(dest, io.LimitReader(src, size+1))
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("restore image changed during copy: %s", name)
	}
	return nil
}

// PublishProtectedRestore moves a completed private stage to an unused final
// path. Protected startup still requires the separately committed authority.
func PublishProtectedRestore(stage, dest string) error {
	if err := syncRestoreDirectories(stage); err != nil {
		return err
	}
	if err := publishRestore(stage, dest); err != nil {
		return err
	}
	return SyncDir(filepath.Dir(dest))
}
