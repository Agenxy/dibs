// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// Package hookcustody reads the one saved native mailbox, not its explicit
// companions. The cache is evidence, never an alternative agent registry.
package hookcustody

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"
)

// File is the existing managed native credential cache.
const File = "harness-session-nonces-v1.json"

// Key is the existing board-scoped managed-credential wire key.
func Key(scope, board string) string { return "credential:v1:" + digest(scope+"\x00"+board) }

// OwnerKey is the physical native session's board-ownership fence.
func OwnerKey(scope string) string { return "custody-session:v1:" + digest(scope) }

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// ReplacementSession is the existing replacement registration's logical scope.
func ReplacementSession(physical, nonce string) string {
	return "claude-child:" + digest(physical+"\x00replacement:"+nonce)
}

// Saved is only the current saved row. Explicit entries are deliberately absent.
type Saved struct {
	Agent, Token, Nonce string
	Generation          uint64
}

// Read refuses unfinished recovery, another board, and inaccessible evidence.
// A missing cache is an unregistered native caller, not a replacement grant.
func Read(dir, physical, board string) (Saved, error) {
	if err := localtransport.CheckDirectoryBoundary(dir); err != nil {
		return Saved{}, err
	}
	raw, err := localtransport.ReadPrivateSingleFile(filepath.Join(dir, File))
	if errors.Is(err, os.ErrNotExist) {
		return Saved{}, nil
	}
	var values map[string]string
	if err != nil || json.Unmarshal(raw, &values) != nil {
		return Saved{}, errors.New("native hook custody is unreadable")
	}
	scope := "claude:" + physical
	owner, encoded := values[OwnerKey(scope)], values[Key(scope, board)]
	if owner == "" && encoded == "" {
		return Saved{}, nil
	}
	var record struct {
		Saved
		ResumeID      string          `json:"resume_id"`
		NonceRejected bool            `json:"nonce_rejected"`
		Replacement   json.RawMessage `json:"replacement"`
	}
	if owner != board || json.Unmarshal([]byte(encoded), &record) != nil ||
		record.Agent == "" || record.Token == "" || record.Nonce == "" ||
		record.ResumeID != "" || record.NonceRejected || len(record.Replacement) != 0 {
		return Saved{}, errors.New("native hook custody is not confirmed for this board")
	}
	return record.Saved, nil
}
