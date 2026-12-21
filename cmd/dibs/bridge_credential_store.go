// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/agenxy/dibs/internal/localtransport"
)

type bridgeCredential struct {
	PrivateOrigin      bool                  `json:"private_origin,omitempty"`
	Generation         uint64                `json:"generation,omitempty"`
	RotateOnAttach     bool                  `json:"rotate_on_attach,omitempty"`
	RetiredNonceDigest string                `json:"retired_nonce_digest,omitempty"`
	Rotation           *stagedBridgeRotation `json:"rotation,omitempty"`
	Agent              string                `json:"agent,omitempty"`
	Name               string                `json:"name,omitempty"`
	NameSerial         uint64                `json:"name_serial,omitempty"`
	Nonce              string                `json:"nonce"`
	Token              string                `json:"token,omitempty"`
	ResumeID           string                `json:"resume_id,omitempty"`
	Transport          string                `json:"transport,omitempty"`
	Explicit           map[string]string     `json:"explicit,omitempty"`
}

type bridgeCredentialStore struct {
	dir      string
	key      string
	ownerKey string
	board    string
}

func newBridgeCredentialStore(dir, scope, board string) bridgeCredentialStore {
	digest := sha256.Sum256([]byte(scope + "\x00" + board))
	return bridgeCredentialStore{
		dir: dir, key: "credential:v1:" + hex.EncodeToString(digest[:]),
		ownerKey: "custody-session:v1:" + fmtNonceDigest(scope), board: board,
	}
}

// The reserved key has no NUL separator, so nonce-only clients preserve the
// string entry without seeing it as a project, role, legacy alias or nonce.
func (s bridgeCredentialStore) change(
	update func(*bridgeCredential) (bool, error),
) (bridgeCredential, error) {
	var credential bridgeCredential
	if err := localtransport.CheckDirectoryBoundary(s.dir); err != nil {
		return credential, err
	}
	unlock, err := lockScopedNonceStore(filepath.Join(s.dir, nonceStore))
	if err != nil {
		return credential, err
	}
	defer unlock()
	path := filepath.Join(s.dir, scopedNonceStore)
	values, err := readBridgeCredentialMap(path)
	if err != nil {
		return credential, err
	}
	if owned := values[s.ownerKey]; owned != "" && owned != s.board {
		return credential, errCredentialBoardChanged
	}
	if record, ok := values[s.key]; ok {
		if json.Unmarshal([]byte(record), &credential) != nil || credential.Nonce == "" ||
			(credential.Agent == "" && credential.Token != "") {
			return bridgeCredential{}, errors.New("invalid managed credential record")
		}
	}
	if update == nil {
		return credential, nil
	}
	changed, err := update(&credential)
	if err != nil || !changed {
		return credential, err
	}
	record, err := json.Marshal(credential)
	if err != nil {
		return bridgeCredential{}, err
	}
	values[s.key], values[s.ownerKey] = string(record), s.board
	return credential, writeNonces(path, values)
}

func readBridgeCredentialMap(path string) (map[string]string, error) {
	raw, err := localtransport.ReadPrivateSingleFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	var values map[string]string
	if json.Unmarshal(raw, &values) != nil || values == nil {
		return nil, errors.New("unreadable scoped credential cache")
	}
	return values, nil
}

var errCredentialBoardChanged = errors.New("this managed session belongs to a different board")

// Token authority belongs to a live transport selection. The recovery nonce
// continues to identify the same mailbox on this authenticated board.
func (s bridgeCredentialStore) onTransport(transport string) (bridgeCredential, error) {
	return s.change(func(record *bridgeCredential) (bool, error) {
		if record.Token == "" || record.Transport == transport {
			return false, nil
		}
		record.Token, record.Transport = "", ""
		return true, nil
	})
}
