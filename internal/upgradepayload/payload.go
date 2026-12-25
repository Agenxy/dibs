// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package upgradepayload copies and checks a paired software distribution.
// It preserves native signatures and never starts a service.
package upgradepayload

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/agenxy/dibs/internal/blobstore"
	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/build"
	"github.com/agenxy/dibs/internal/machoidentity"
	"github.com/agenxy/dibs/internal/procexec"
	"github.com/agenxy/dibs/internal/selfupdate"
)

// ProvenVersion preserves the upgrade policy for identifiable prior builds.
func ProvenVersion(version string) bool {
	return version != "" && version != "devel" && !strings.HasSuffix(version, ".dirty")
}

// Matches checks paired CLI/daemon build identity and any required native app.
func Matches(dir, version string, bundled bool) bool {
	daemon, err := readBinary(filepath.Join(dir, "dibd"), version, "dibd")
	if err != nil {
		return false
	}
	cli, err := readBinary(filepath.Join(dir, "dibs"), version, "dibs")
	if err != nil || !slices.Equal(daemon.Settings, cli.Settings) {
		return false
	}
	if runtime.GOOS == "darwin" && bundled {
		if app, err := machoidentity.PairedApp(filepath.Join(dir, "dibd")); err != nil || app == "" {
			return false
		}
	}
	return true
}

func readBinary(path, version, name string) (*buildinfo.BuildInfo, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("missing or nonregular previous %s", name)
	}
	record, err := buildinfo.ReadFile(path)
	if err != nil {
		return nil, err
	}
	got, err := build.ArtifactVersion(record)
	if err != nil || got != version || !strings.HasSuffix(record.Path, "/cmd/"+name) {
		return nil, fmt.Errorf("previous %s does not belong to build %s", name, version)
	}
	return record, nil
}

// Digest streams the complete file bytes into a SHA-256 digest.
func Digest(path string) (string, error) {
	binary, err := os.Open(path) // #nosec G304 -- verified previous payload path
	if err != nil {
		return "", err
	}
	defer func() { _ = binary.Close() }()
	digest := sha256.New()
	if _, err := io.Copy(digest, binary); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// CheckSpace requires the estimated copy bytes and one MiB staging margin.
func CheckSpace(dir string, bytes uint64) error {
	free, err := blobstore.FreeBytesAt(dir)
	if err != nil {
		return fmt.Errorf("could not measure space for the pre-upgrade copy: %w", err)
	}
	if free < bytes || free-bytes < 1<<20 {
		return fmt.Errorf("pre-upgrade copy needs %d bytes plus staging overhead, only %d available", bytes, free)
	}
	return nil
}

// Bytes estimates payload space using the same paired-app resolution as Copy.
func Bytes(dir string) (uint64, error) {
	var bytes uint64
	for _, name := range selfupdate.Payload() {
		path, err := entry(dir, name)
		if err != nil {
			return 0, err
		}
		err = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if size := info.Size(); info.Mode().IsRegular() && size >= 0 {
				bytes += uint64(size)
			}
			return nil
		})
		if err != nil && (!errors.Is(err, fs.ErrNotExist) || !Optional(name)) {
			return 0, err
		}
	}
	return bytes, nil
}

// Replace stages a private copy before replacing the one retained payload.
func Replace(source, dest string) error {
	return replace(source, dest, nil)
}

func replace(source, dest string, verify func(string) error) error {
	dir, err := os.MkdirTemp(filepath.Dir(dest), ".dibs-previous-")
	if err != nil {
		return err
	}
	clean := true
	defer func() {
		if clean {
			_ = os.RemoveAll(dir)
		}
	}()
	stage := filepath.Join(dir, "payload")
	if err := Copy(source, stage); err != nil {
		return err
	}
	if verify != nil {
		if err := verify(stage); err != nil {
			return err
		}
	}
	old := filepath.Join(dir, "old")
	moveErr := os.Rename(dest, old)
	if moveErr != nil && !errors.Is(moveErr, os.ErrNotExist) {
		return moveErr
	}
	if err := os.Rename(stage, dest); err != nil {
		if moveErr == nil {
			if restoreErr := os.Rename(old, dest); restoreErr != nil {
				clean = false
				return errors.Join(err, fmt.Errorf("the previous payload is still at %s: %w", old, restoreErr))
			}
		}
		return err
	}
	return boardbackup.SyncDir(filepath.Dir(dest))
}

// Copy retains executable bytes and uses ditto to preserve native app metadata.
func Copy(source, dest string) error {
	if err := os.Mkdir(dest, 0o700); err != nil {
		return err
	}
	for _, name := range selfupdate.Payload() {
		path, err := entry(source, name)
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) && Optional(name) {
			continue
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dest, name)
		if name == "Dibs.app" && info.IsDir() {
			// #nosec G204 -- fixed system tool copying an existing validated bundle.
			if err := procexec.Command(context.Background(), "/usr/bin/ditto", path, target).Run(); err != nil {
				return err
			}
			continue
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("previous payload %s must be a regular file", name)
		}
		if err := CopyExecutable(path, target, info.Mode().Perm()&0o700); err != nil {
			return err
		}
	}
	return boardbackup.SyncDir(dest)
}

func entry(source, name string) (string, error) {
	if name == "Dibs.app" && runtime.GOOS == "darwin" {
		if app, err := machoidentity.PairedApp(filepath.Join(source, "dibd")); app != "" || err != nil {
			return app, err
		}
	}
	return filepath.Join(source, name), nil
}

// Optional identifies payload components absent from older or non-Mac installs.
func Optional(name string) bool {
	return name == "Dibs.app" || name == "dibs-presence"
}

// CopyExecutable writes a new inode without changing the source code signature.
func CopyExecutable(source, dest string, mode os.FileMode) error {
	in, err := os.Open(source) // #nosec G304 -- retained payload regular file
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_EXCL|os.O_CREATE, mode) // #nosec G304 -- private staging
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	return errors.Join(err, out.Close())
}
