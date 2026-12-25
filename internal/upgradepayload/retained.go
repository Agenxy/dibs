// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package upgradepayload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"

	"github.com/agenxy/dibs/internal/boardbackup"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machoidentity"
	"github.com/agenxy/dibs/internal/selfupdate"
)

const (
	damageRecordName  = "retained-payload.json"
	maxRecordBytes    = 1 << 20
	maxPayloadEntries = 4096
)

type damageRecord struct {
	Version int               `json:"version"`
	Files   map[string]string `json:"files"`
}

// RetainInstalled preserves the last build admitted to write this board, not
// the last process which answered a request. The optional cache receipt detects
// damage only: the same user can change both it and the executable bytes.
// A retained copy never grants previous_verified; the old daemon must still
// verify the exact stopped board copy before rollback can be offered.
func RetainInstalled(board, installed string) (string, error) {
	version, err := boardbackup.ServingBuild(board)
	if err != nil {
		return "", err
	}
	if !ProvenVersion(version) {
		return "", fmt.Errorf("no identifiable last build admitted to write this board (%q)", version)
	}
	cache := boardbackup.UpgradePayloadCache(board)
	bundled := installedHasPairedApp(installed)
	var cacheFailure error
	if Matches(cache, version, bundled) {
		cacheFailure = CheckRecord(cache)
		if cacheFailure == nil {
			return fmt.Sprintf("previous admitted build %s is already retained", version), nil
		}
	}
	if !Matches(installed, version, bundled) {
		missing := fmt.Errorf("no intact cache or installed pair matches last admitted build %s", version)
		return "", errors.Join(missing, cacheFailure)
	}
	if err := boardbackup.PrepareUpgradeStore(filepath.Dir(cache)); err != nil {
		return "", err
	}
	bytes, err := Bytes(installed)
	if err != nil {
		return "", err
	}
	if err := CheckSpace(filepath.Dir(cache), bytes); err != nil {
		return "", err
	}
	want, err := payloadRecord(installed)
	if err != nil {
		return "", err
	}
	err = replace(installed, cache, func(stage string) error {
		got, err := payloadRecord(stage)
		if err != nil {
			return err
		}
		if !maps.Equal(want.Files, got.Files) || !Matches(stage, version, bundled) {
			return errors.New("installed software changed during its retained copy")
		}
		return writeRecord(stage, want)
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("retained last admitted build %s before replacing installed software", version), nil
}

func installedHasPairedApp(installed string) bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	app, err := machoidentity.PairedApp(filepath.Join(installed, "dibd"))
	return err == nil && app != ""
}

// CheckRecord detects changes since retention. Legacy caches have no receipt
// and remain usable; the old daemon's stopped-board check is still mandatory.
func CheckRecord(dir string) error {
	return checkRecordAt(dir, dir)
}

// CheckCopiedRecord checks the copied payload against its source cache's
// optional damage receipt before that exact copy enters an immutable cut.
func CheckCopiedRecord(source, copied string) error {
	return checkRecordAt(source, copied)
}

func checkRecordAt(source, copied string) error {
	if err := localtransport.CheckDirectoryBoundary(source); err != nil {
		return err
	}
	path := filepath.Join(source, damageRecordName)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() > maxRecordBytes {
		return errors.New("retained software damage record is nonregular or too large")
	}
	f, err := os.Open(path) // #nosec G304 -- fixed receipt in the private cache
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	body, err := io.ReadAll(io.LimitReader(f, maxRecordBytes+1))
	if err != nil || len(body) > maxRecordBytes {
		return errors.New("cannot read bounded retained software damage record")
	}
	var want damageRecord
	if err := json.Unmarshal(body, &want); err != nil {
		return fmt.Errorf("invalid retained software damage record: %w", err)
	}
	if want.Version != 1 || len(want.Files) == 0 || len(want.Files) > maxPayloadEntries {
		return errors.New("invalid retained software damage record version or entry count")
	}
	got, err := payloadRecord(copied)
	if err != nil {
		return err
	}
	if !maps.Equal(want.Files, got.Files) {
		return errors.New("retained software does not match its copy-time damage record")
	}
	return nil
}

func payloadRecord(dir string) (damageRecord, error) {
	record := damageRecord{Version: 1, Files: make(map[string]string)}
	for _, name := range selfupdate.Payload() {
		path, err := entry(dir, name)
		if err != nil {
			return record, err
		}
		root := path
		err = filepath.WalkDir(root, func(path string, item fs.DirEntry, err error) error {
			if errors.Is(err, os.ErrNotExist) && Optional(name) {
				return nil
			}
			if err != nil {
				return err
			}
			return record.addEntry(root, name, path, item)
		})
		if err != nil {
			return record, err
		}
	}
	return record, nil
}

func (record *damageRecord) addEntry(root, name, path string, item fs.DirEntry) error {
	if len(record.Files) >= maxPayloadEntries {
		return errors.New("retained software has too many payload entries")
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	value, err := entryDigest(path, item)
	if err != nil {
		return err
	}
	record.Files[filepath.ToSlash(filepath.Join(name, rel))] = value
	return nil
}

func entryDigest(path string, item fs.DirEntry) (string, error) {
	if item.IsDir() {
		return "directory", nil
	}
	if item.Type()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256([]byte(target))
		return "link:" + hex.EncodeToString(sum[:]), nil
	}
	if !item.Type().IsRegular() {
		return "", fmt.Errorf("retained software contains nonregular entry %s", path)
	}
	sum, err := Digest(path)
	return "file:" + sum, err
}

func writeRecord(dir string, record damageRecord) error {
	body, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(body) > maxRecordBytes {
		return errors.New("retained software damage record exceeds its size limit")
	}
	path := filepath.Join(dir, damageRecordName)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- new private stage
	if err != nil {
		return err
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close(), boardbackup.SyncDir(dir))
}
