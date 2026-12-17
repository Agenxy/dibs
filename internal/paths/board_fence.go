// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package paths

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"github.com/agenxy/dibs/internal/localtransport"
)

const boardFenceFile = "relocated-hub.json"

// BoardFence records the verified destination and the stopped source's ledger cut.
type BoardFence struct {
	BoardURL string `json:"board_url"`
	KeyPin   string `json:"key_pin"`
	NodeID   string `json:"node_id"`
	Serial   uint64 `json:"serial"`
}

// LockBoardDirectory excludes a daemon or another profile publisher.
// The caller must have selected and checked the directory first.
func LockBoardDirectory(dir string) (func(), error) {
	// #nosec G304 -- fixed name inside the operator-selected data directory.
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := LockExclusive(f, false); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = UnlockAndClose(f) }, nil
}

// ReadBoardFence distinguishes an absent fence from one that cannot be read.
func ReadBoardFence(dir string) (*BoardFence, error) {
	path := filepath.Join(dir, boardFenceFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("hub fence is not a regular file")
	}
	data, err := localtransport.ReadPrivateFile(path)
	if err != nil {
		return nil, err
	}
	var fence BoardFence
	if err := json.Unmarshal(data, &fence); err != nil {
		return nil, err
	}
	if fence.BoardURL == "" || fence.KeyPin == "" || fence.NodeID == "" {
		return nil, errors.New("missing hub URL, key pin or node ID")
	}
	return &fence, nil
}

// WriteBoardFence publishes the fence durably while the source directory is locked.
func WriteBoardFence(dir string, fence BoardFence) error {
	f, err := os.CreateTemp(dir, ".relocated-hub-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err = json.NewEncoder(f).Encode(fence); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, boardFenceFile)); err != nil {
		return err
	}
	return syncBoardDirectory(dir)
}

// RemoveBoardFence is the explicit, offline rollback override.
func RemoveBoardFence(dir string) error {
	if err := os.Remove(filepath.Join(dir, boardFenceFile)); err != nil {
		return err
	}
	return syncBoardDirectory(dir)
}

func syncBoardDirectory(dir string) error {
	if runtime.GOOS == "windows" {
		return nil // Windows does not support syncing a directory handle.
	}
	// #nosec G304 -- the operator-selected board directory.
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); !errors.Is(err, os.ErrInvalid) {
		return err
	}
	return nil
}
