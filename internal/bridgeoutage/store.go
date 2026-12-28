// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package bridgeoutage

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/paths"
)

// Fixed profile-local derived filenames, not ledger or credential material.
const (
	StateFile = "bridge-outage.json"
	LockFile  = ".bridge-outage.lock"
)

// Record persists an attempt, not OS acceptance or human visibility.
type Record struct {
	Version   int    `json:"version"`
	Binding   string `json:"binding"`
	Attempted bool   `json:"attempted"`
}

// Store is a derived local notification receipt, not board/agent state.
// Current rechecks the selected profile's public trust/identity immediately
// before mutation, so an old monitor cannot overwrite a newly switched profile.
type Store struct {
	Dir, Binding string
	// LegacyBinding is the previous public-trust digest for the same profile
	// selection. Carry its latch until recovery commits the current binding.
	LegacyBinding string
	Current       func() (string, error)
}

func validBinding(key string) bool {
	decoded, err := hex.DecodeString(key)
	return err == nil && len(decoded) == 32 && hex.EncodeToString(decoded) == key
}

func (s Store) check() error {
	if !validBinding(s.Binding) || s.Current == nil {
		return errors.New("outage receipt needs a current verified profile binding")
	}
	current, err := s.Current()
	if err != nil {
		return err
	}
	if current != s.Binding {
		return errors.New("outage profile binding changed; old monitor must end")
	}
	return localtransport.CheckDirectoryBoundary(s.Dir)
}

// Load validates the current binding and returns its previous attempt, if any.
func (s Store) Load() (Record, error) {
	if err := s.check(); err != nil {
		return Record{}, err
	}
	record, err := Inspect(s.Dir)
	if errors.Is(err, os.ErrNotExist) || err == nil && record.Binding != s.Binding && record.Binding != s.LegacyBinding {
		// A deliberately changed trust/profile binding starts fresh grace.
		return Record{Version: 1, Binding: s.Binding}, nil
	}
	return record, err
}

// Inspect reads only the bounded derived receipt, never a credential or board
// state. It does not create, repair, clear or consume it; doctor shares this
// parser with the live monitor so an unknown receipt is not silently hidden.
func Inspect(dir string) (Record, error) {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return Record{}, err
	}
	path := filepath.Join(dir, StateFile)
	info, err := os.Lstat(path)
	if err != nil {
		return Record{}, err
	}
	if info.Size() > 4096 {
		return Record{}, errors.New("outage receipt exceeds its fixed size bound; inspect it")
	}
	if err := localtransport.PrivateSingleLinkFile(path); err != nil {
		return Record{}, err
	}
	body, err := localtransport.ReadPrivateFile(path)
	if err != nil {
		return Record{}, err
	}
	var wire struct {
		Version   int    `json:"version"`
		Binding   string `json:"binding"`
		Attempted *bool  `json:"attempted"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil || wire.Version != 1 ||
		!validBinding(wire.Binding) || wire.Attempted == nil {
		return Record{}, errors.New("invalid outage receipt; alert history is unknown, coordination continues")
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return Record{}, errors.New("outage receipt has trailing data; alert history is unknown")
	}
	return Record{Version: wire.Version, Binding: wire.Binding, Attempted: *wire.Attempted}, nil
}

// Claim atomically marks the single attempt BEFORE any posting is requested.
// Two overlapping bridge images share the same protected lock and receipt.
func (s Store) Claim() (bool, error) { return s.update(true) }

// Clear records recovery before a later outage may attempt another notice.
func (s Store) Clear() error {
	_, err := s.update(false)
	return err
}

func (s Store) update(attempted bool) (bool, error) {
	if err := s.check(); err != nil {
		return false, err
	}
	lock, err := localtransport.OpenPrivateLock(filepath.Join(s.Dir, LockFile))
	if err != nil {
		return false, err
	}
	defer func() { _ = paths.UnlockAndClose(lock) }()
	if err := paths.LockExclusive(lock, false); err != nil {
		return false, fmt.Errorf("outage receipt lock unavailable; alert state unknown: %w", err)
	}
	record, err := s.Load()
	if err != nil || record.Attempted == attempted {
		return false, err
	}
	record.Attempted = attempted
	record.Binding = s.Binding
	f, err := os.CreateTemp(s.Dir, ".bridge-outage-*")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := localtransport.PrivateFile(f.Name(), false); err != nil {
		_ = f.Close()
		return false, err
	}
	writeErr := json.NewEncoder(f).Encode(record)
	if err := errors.Join(writeErr, f.Sync(), f.Close()); err != nil {
		return false, err
	}
	if err := s.check(); err != nil {
		return false, err
	}
	if err := os.Rename(f.Name(), filepath.Join(s.Dir, StateFile)); err != nil {
		return false, err
	}
	// Persist the publication before allowing the caller's external post.
	directory, err := os.Open(s.Dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil {
		return false, err
	}
	return true, nil
}
