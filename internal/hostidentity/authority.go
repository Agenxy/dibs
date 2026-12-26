// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package hostidentity resolves Dibs host identity from explicit process
// configuration and machine-local authority for a particular board.
package hostidentity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/machineid"
	"github.com/agenxy/dibs/internal/paths"
	"github.com/agenxy/dibs/internal/supgang"
)

const (
	// HostOverride supplies the identity for one configured process.
	HostOverride = "DIBS_HOST_ID"
	// JoinedBoardFile remembers the verified board node in a joined profile.
	JoinedBoardFile = "joined_board_node_id"
)

// ErrNoFingerprint explains how to configure a machine with no OS identity.
var ErrNoFingerprint = errors.New("this computer has no stable fingerprint; " +
	"set DIBS_MACHINE_ID to its stable local value")

type record struct {
	Version int    `json:"version"`
	Board   string `json:"board"`
	Machine string `json:"machine"`
	Host    string `json:"host"`
}

// Preferred is the shared resolution order for the daemon and all CLI
// bridges, including plugin invocations. Relocation separately needs
// observed authority, so it calls Bound without the process override.
func Preferred(board string) (string, error) {
	if id := strings.TrimSpace(os.Getenv(HostOverride)); id != "" {
		return id, nil
	}
	if board == "" {
		return "", nil
	}
	id, err := Bound(board)
	// Ordinary clients still have the legacy identity path when there is
	// no fingerprint. Binding and relocation require a fingerprint.
	if errors.Is(err, ErrNoFingerprint) {
		return "", nil
	}
	return id, err
}

// Retained returns the last serving identity when the local binding cannot be
// read. It is for ordinary operation, not relocation proof.
func Retained(dir string) string {
	if id := supgang.RememberedNodeID(dir); id != "" {
		return id
	}
	data, err := localtransport.ReadPrivateFile(filepath.Join(dir, "host_id"))
	if id := strings.TrimSpace(string(data)); err == nil && validID(id) {
		return id
	}
	return ""
}

// Bound returns only authority recorded on this computer for this board.
func Bound(board string) (string, error) {
	if !localtransport.Supported() {
		return "", nil
	}
	key, path, err := authorityPath(board)
	if err != nil {
		return "", err
	}
	return readRecord(key, path)
}

// ProfileBoard reads the board namespace without treating the joined
// profile as a daemon's ledger directory.
func ProfileBoard(dir string) string {
	if dir == "" {
		return ""
	}
	for _, name := range []string{"node_id", JoinedBoardFile} {
		data, err := localtransport.ReadPrivateFile(filepath.Join(dir, name))
		if value := strings.TrimSpace(string(data)); err == nil && validID(value) {
			return value
		}
	}
	return ""
}

// ForeignProfile prevents a bridge opening a copied daemon directory from
// stamping calls with the source computer's cached identity.
func ForeignProfile(dir string) bool {
	data, err := localtransport.ReadPrivateFile(filepath.Join(dir, "machine"))
	here, recorded := machineid.Fingerprint(), strings.TrimSpace(string(data))
	return err == nil && recorded != "" && here != "" && here != recorded
}

func validID(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsAny(id, " \t\r\n\x00")
}

func authorityPath(board string) (record, string, error) {
	board = strings.TrimSpace(board)
	if !validID(board) {
		return record{}, "", errors.New("a verified board node ID is required")
	}
	machine := machineid.Fingerprint()
	if machine == "" {
		return record{}, "", ErrNoFingerprint
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return record{}, "", errors.New("machine authority requires the owner's home directory")
	}
	key := record{Version: 1, Board: board, Machine: machine}
	sum := sha256.Sum256([]byte(board + "\x00" + machine))
	return key, filepath.Join(home, ".dibs-run", "machine-authority", hex.EncodeToString(sum[:])+".json"), nil
}

func readRecord(key record, path string) (string, error) {
	for _, dir := range []string{filepath.Dir(filepath.Dir(path)), filepath.Dir(path)} {
		if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "", nil
			}
			return "", err
		}
	}
	data, err := localtransport.ReadPrivateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var saved record
	if len(data) > 4096 || json.Unmarshal(data, &saved) != nil ||
		saved.Version != key.Version || saved.Board != key.Board || saved.Machine != key.Machine || !validID(saved.Host) {
		return "", fmt.Errorf("machine authority %s does not match this board and computer; "+
			"inspect and move it aside before rebinding", path)
	}
	return saved.Host, nil
}

// Bind records an identity already established by the operator's local
// profile. It is idempotent and refuses to rebind this computer to another ID.
func Bind(board, host string, profiles []string) error {
	if !validID(host) {
		return errors.New("the selected profile has no valid existing host ID")
	}
	binding, unlock, err := LockBinding(board, profiles)
	if err != nil {
		return err
	}
	defer unlock()
	return binding.Bind(host)
}

// Binding is machine-local board authority held under the writer lock.
type Binding struct {
	folder, path string
	key          record
}

// LockBinding excludes all Bind calls while a replacement checks and binds
// the exact host ID. Release only after publication or a cold refusal.
func LockBinding(board string, profiles []string) (*Binding, func(), error) {
	key, path, err := authorityPath(board)
	if err != nil {
		return nil, nil, err
	}
	folder, err := prepareAuthorityFolder(filepath.Dir(path), profiles)
	if err != nil {
		return nil, nil, err
	}
	lock, err := localtransport.OpenPrivateLock(filepath.Join(folder, ".lock"))
	if err != nil {
		return nil, nil, err
	}
	if err := paths.LockExclusive(lock, true); err != nil {
		_ = lock.Close()
		return nil, nil, err
	}
	return &Binding{folder: folder, path: path, key: key}, func() { _ = paths.UnlockAndClose(lock) }, nil
}

// Current reads the locked binding. An absent binding is an empty ID.
func (b *Binding) Current() (string, error) {
	return readRecord(b.key, b.path)
}

// Bind publishes host only when no different ID already owns the binding.
func (b *Binding) Bind(host string) error {
	if !validID(host) {
		return errors.New("the selected profile has no valid existing host ID")
	}
	existing, err := b.Current()
	if err != nil || existing == host {
		return err
	}
	if existing != "" {
		return fmt.Errorf("this machine is already bound to host ID %q for this board; selected profile names %q",
			existing, host)
	}
	key := b.key
	key.Host = host
	return writeRecord(b.folder, b.path, key)
}

func prepareAuthorityFolder(dir string, profiles []string) (string, error) {
	parent := filepath.Dir(dir)
	home, err := filepath.EvalSymlinks(filepath.Dir(parent))
	if err != nil {
		return "", err
	}
	folder := filepath.Join(home, filepath.Base(parent), filepath.Base(dir))
	for _, profile := range profiles {
		resolved, err := filepath.EvalSymlinks(profile)
		if errors.Is(err, os.ErrNotExist) {
			resolved, err = paths.Canonical(profile), nil
		}
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(resolved, folder)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("machine authority must be outside the selected profile %s", profile)
		}
	}
	for _, dir := range []string{filepath.Dir(folder), folder} {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
		if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
			return "", err
		}
	}
	return folder, nil
}

func writeRecord(folder, path string, key record) error {
	tmp, err := os.CreateTemp(folder, ".binding-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	err = json.NewEncoder(tmp).Encode(key)
	err = errors.Join(err, tmp.Sync(), tmp.Close())
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(folder) // #nosec G304 -- private authority directory
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
