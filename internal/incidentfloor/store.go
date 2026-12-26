// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package incidentfloor stores protected startup authority outside board data.
package incidentfloor

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
)

var (
	errNoOutsideStore   = errors.New("no private home for authority outside this profile")
	errStoreInsideBoard = errors.New("the incident authority store would be inside the board")
)

const (
	// A local record can hold several individually bounded transfer artifacts
	// and an escaped local profile path. Keep their aggregate bounded separately.
	authorityLimit = 64 << 10

	creating   = "creating"
	converting = "converting"
	ready      = "ready"
	pending    = "pending"
	// ModeHeader is returned on authenticated MCP and board responses after startup.
	ModeHeader = "X-Dibs-Incident-Protection"
	// CustodyHeader reports offline recovery enrollment on authenticated MCP and board responses.
	CustodyHeader = "X-Dibs-Incident-Custody"
)

// Record is the local authority for one profile, separate from all board
// copies and backups. The owning server account controls this directory.
type Record struct {
	Version    int                `json:"version"`
	Phase      string             `json:"phase"`
	Profile    string             `json:"profile"`
	Machine    string             `json:"machine"`
	Board      string             `json:"board"`
	Floor      core.IncidentFloor `json:"floor"`
	KeyID      string             `json:"board_key_id,omitempty"`
	Conversion *Conversion        `json:"conversion,omitempty"`
	Custody    *Custodian         `json:"custody,omitempty"`
	Recovery   *Recovery          `json:"recovery,omitempty"`
}

type envelope struct {
	Record json.RawMessage `json:"record"`
	Tag    string          `json:"tag"`
}

// Store is bound to a canonical profile path, independently of anything a
// copied board claims about its identity. The caller holds the board lock.
type Store struct {
	home, dir, profile, path string
}

// ForProfile locates storage under the serving account's private home, never
// a directory supplied by the board or the temporary registry fallback.
func ForProfile(profile string) (Store, error) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return Store{}, fmt.Errorf("protected startup needs an absolute server home: %w", errNoOutsideStore)
	}
	parent := filepath.Join(home, ".dibs-run")
	dir := filepath.Join(parent, "incident-floors")
	profile = paths.Canonical(profile)
	rel, err := filepath.Rel(profile, paths.Canonical(dir))
	if err != nil {
		return Store{}, fmt.Errorf("compare the incident authority and board paths: %w: %w", errNoOutsideStore, err)
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return Store{}, fmt.Errorf("choose an incident authority directory outside the board: %w", errStoreInsideBoard)
	}
	sum := sha256.Sum256([]byte(profile))
	path := filepath.Join(dir, hex.EncodeToString(sum[:])+".json")
	return Store{home: parent, dir: dir, profile: profile, path: path}, nil
}

// Exists observes the authority path without creating or authenticating it.
// Legacy startup uses it to refuse a known protected profile even when an
// earlier board copy has lost the ledger marker.
func (s Store) Exists() (bool, error) {
	_, err := os.Lstat(s.path) // #nosec G703 -- name derived from the canonical profile digest
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Load authenticates the outside record. It never recreates a missing record
// or key. An invalid record is distinct from an absent record.
func (s Store) Load() (Record, error) {
	if err := s.checkBoundary(); err != nil {
		return Record{}, err
	}
	raw, err := localtransport.ReadPrivateSingleFile(s.path)
	if err != nil {
		return Record{}, err
	}
	var env envelope
	if err := decodeBounded(raw, &env, authorityLimit); err != nil {
		return Record{}, err
	}
	key, err := localtransport.ReadPrivateSingleFile(filepath.Join(s.dir, "auth.key"))
	if err != nil {
		return Record{}, fmt.Errorf("read outside incident authentication key: %w", err)
	}
	defer clear(key)
	tag, err := hex.DecodeString(env.Tag)
	if err != nil || len(key) != 32 || !hmac.Equal(tag, authenticate(key, env.Record)) {
		return Record{}, errors.New("outside incident record authentication failed")
	}
	var rec Record
	if err := decodeBounded(env.Record, &rec, authorityLimit); err != nil {
		return Record{}, err
	}
	return rec, s.validate(rec)
}

func (s Store) validate(rec Record) error {
	if err := s.validateProfile(rec); err != nil {
		return err
	}
	if rec.Recovery != nil || rec.Custody != nil {
		return validateCustodyRecord(rec)
	}
	switch rec.Phase {
	case creating:
		if rec.Floor.Number != 0 || rec.KeyID != "" {
			return errors.New("invalid initial incident transaction")
		}
	case converting:
		return validateConversionRecord(rec)
	case ready, pending:
	default:
		return errors.New("outside incident record has an unknown phase")
	}
	if rec.Conversion != nil {
		return errors.New("outside incident record has unexpected conversion state")
	}
	return nil
}

func (s Store) validateProfile(rec Record) error {
	machine := machineid.Fingerprint()
	if rec.Version != 1 || rec.Profile != s.profile || machine == "" || rec.Machine != machine ||
		rec.Board == "" || len(rec.Floor.Binding) != 32 {
		return errors.New("outside incident record belongs to a different or unverified installation")
	}
	return nil
}

func validateConversionRecord(rec Record) error {
	if rec.Conversion == nil || rec.Floor.Number != 0 || rec.Conversion.Cut.Board != rec.Board ||
		rec.Conversion.Cut.KeyID != rec.KeyID {
		return errors.New("invalid pending protected conversion")
	}
	return rec.Conversion.Cut.validate()
}

func decode(raw []byte, dest any) error {
	return decodeBounded(raw, dest, TransferLimit)
}

func decodeBounded(raw []byte, dest any, limit int) error {
	if len(raw) > limit {
		return errors.New("outside incident record is oversized")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil {
		return fmt.Errorf("decode outside incident record: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("outside incident record has trailing data")
	}
	return nil
}

func (s Store) checkBoundary() error {
	for _, path := range []string{s.home, s.dir} {
		if err := localtransport.CheckDirectoryBoundary(path); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) initializeStore() error {
	for _, path := range []string{s.home, s.dir} {
		if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := localtransport.CheckDirectoryBoundary(path); err != nil {
			return err
		}
		if err := syncDirectory(filepath.Dir(path)); err != nil {
			return err
		}
	}
	var key [32]byte
	defer clear(key[:])
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	err := publishFile(s.dir, "auth.key", key[:], false)
	if errors.Is(err, os.ErrExist) {
		return nil // another profile's initialization may create the shared key
	}
	return err
}

func (s Store) write(rec Record, replace bool) error {
	key, err := localtransport.ReadPrivateSingleFile(filepath.Join(s.dir, "auth.key"))
	if err != nil {
		return err
	}
	defer clear(key)
	if len(key) != 32 {
		return errors.New("outside incident authentication key has the wrong size")
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	sealed, err := json.Marshal(envelope{raw, hex.EncodeToString(authenticate(key, raw))})
	if err != nil {
		return err
	}
	if len(sealed) > authorityLimit {
		return errors.New("outside incident record is oversized")
	}
	return publishFile(s.dir, filepath.Base(s.path), sealed, replace)
}

func authenticate(key, raw []byte) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("dibs incident-floor authority v1\x00"))
	_, _ = mac.Write(raw)
	return mac.Sum(nil)
}

// publishFile syncs content before making its final name visible, then syncs
// the containing directory. Incomplete files use an ignored private name.
func publishFile(dir, name string, data []byte, replace bool) error {
	file, err := os.CreateTemp(dir, ".incident-floor-")
	if err != nil {
		return err
	}
	// #nosec G703 -- remove only the file generated by MkdirTemp/CreateTemp in this checked directory.
	defer func() { _ = os.Remove(file.Name()) }()
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err != nil {
		return err
	}
	dest := filepath.Join(dir, name)
	if replace {
		err = os.Rename(file.Name(), dest) // #nosec G703 -- fixed record name inside the checked private directory
	} else {
		err = renameNew(file.Name(), dest)
	}
	if err != nil {
		return err
	}
	return syncDirectory(dir)
}

func syncDirectory(path string) error {
	d, err := os.Open(path) // #nosec G304 G703 -- checked authority directory or its parent
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
