// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Walk one complete string-map without retaining credential values. Duplicate
// keys are corruption, not permission to silently discard their earlier value.
func walkRecoveryDocument(src io.Reader, observe func(string, string)) error {
	dec := json.NewDecoder(src)
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return errors.New("recovery cache is not a complete string-map object")
	}
	seen := map[string]bool{}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return errors.New("recovery cache key is unreadable")
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return errors.New("recovery cache has a duplicate or invalid key; keep it for review")
		}
		seen[key] = true
		token, err = dec.Token()
		value, ok := token.(string)
		if err != nil || !ok {
			return errors.New("recovery cache has an unreadable non-string value")
		}
		observe(key, value)
	}
	if token, err := dec.Token(); err != nil || token != json.Delim('}') {
		return errors.New("recovery cache is incomplete")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("recovery cache has trailing content")
	}
	return nil
}

// Doctor keeps only key identities, use-record presence and nonce digests.
// It never retains or prints the credentials it streams past.
func scanRecoveryNameCounts(src io.Reader) ([]recoveryNameCount, error) {
	names := map[string]*recoveryNameInventory{}
	uses := map[string]bool{}
	err := walkRecoveryDocument(src, func(key, value string) {
		if scope, ok := strings.CutPrefix(key, nonceScopePrefix); ok {
			uses[scope] = true
		}
		row, known := recoveryNonceEntry(key, value)
		if !known {
			return
		}
		if names[row.name] == nil {
			names[row.name] = &recoveryNameInventory{scopes: map[string]bool{}, values: map[string]bool{}}
		}
		names[row.name].scopes[row.scope] = true
		names[row.name].values[fmtNonceDigest(value)] = true
	})
	if err != nil {
		return nil, err
	}
	return countRecoveryNames(names, uses), nil
}
