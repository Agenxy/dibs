// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"slices"
	"strings"
)

const (
	retainedNoncePrefix       = "retained-nonce:v1:" // #nosec G101 -- frozen key namespace, not a credential.
	retiredNamePrefix         = "retired-name:v1:"
	recoveryCacheBackupPrefix = "recovery-cache-before-retirement-"
	recoveryCacheWarnAt       = 40_000_000 // MB here is decimal; the existing write limit is160MiB.
)

type recoveryNonceRow struct{ scope, name string }

// Unknown shapes are not disposal authority. Recognize only absolute native
// project keys, exact generated scope names and their verified nonce copies.
func recoveryNonceEntry(key, value string) (recoveryNonceRow, bool) {
	project, suffix, found := strings.Cut(key, "\x00")
	project = strings.TrimPrefix(project, "dir:v1:")
	if !found || !filepath.IsAbs(project) || value == "" {
		return recoveryNonceRow{}, false
	}
	scope, copyKey, more := strings.Cut(suffix, "\x00")
	if more && copyKey != "choice" && copyKey != fmtNonceDigest(value) {
		return recoveryNonceRow{}, false
	}
	rest, found := strings.CutPrefix(scope, scopedNamePrefix)
	digest, name, hasName := strings.Cut(rest, ":")
	if !found || !hasName || name == "" || strings.ContainsRune(name, '\x00') ||
		len(digest) != sha256.Size*2 || strings.ToLower(digest) != digest {
		return recoveryNonceRow{}, false
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return recoveryNonceRow{}, false
	}
	return recoveryNonceRow{scope: scope, name: name}, true
}

type recoveryNameCount struct {
	Name            string `json:"name"`
	Scopes          int    `json:"scopes"`
	WithUseRecord   int    `json:"with_use_record"`
	UntrackedScopes int    `json:"untracked_scopes"`
	DistinctValues  int    `json:"distinct_values"`
}

type recoveryNameInventory struct{ scopes, values map[string]bool }

func recoveryNameCounts(all map[string]string) []recoveryNameCount {
	names := map[string]*recoveryNameInventory{}
	uses := map[string]bool{}
	for key, value := range all {
		if scope, ok := strings.CutPrefix(key, nonceScopePrefix); ok {
			uses[scope] = true
		}
		row, known := recoveryNonceEntry(key, value)
		if !known {
			continue
		}
		if names[row.name] == nil {
			names[row.name] = &recoveryNameInventory{scopes: map[string]bool{}, values: map[string]bool{}}
		}
		names[row.name].scopes[row.scope] = true
		names[row.name].values[fmtNonceDigest(value)] = true
	}
	return countRecoveryNames(names, uses)
}

func countRecoveryNames(names map[string]*recoveryNameInventory, uses map[string]bool) []recoveryNameCount {
	counts := make([]recoveryNameCount, 0, len(names))
	for name, group := range names {
		used := 0
		for scope := range group.scopes {
			if uses[scope] {
				used++
			}
		}
		counts = append(counts, recoveryNameCount{
			Name: name, Scopes: len(group.scopes), WithUseRecord: used,
			UntrackedScopes: len(group.scopes) - used, DistinctValues: len(group.values),
		})
	}
	slices.SortFunc(counts, func(a, b recoveryNameCount) int { return strings.Compare(a.Name, b.Name) })
	return counts
}

func recoveryRetirementRows(all map[string]string, name string) (map[string]bool, map[string]string) {
	protected := map[string]bool{}
	for key, value := range all {
		if strings.HasPrefix(key, scopedNonceOwnerPrefix) {
			protected[value] = true
		}
	}
	remove := map[string]bool{}
	scopes := map[string]string{}
	for key, value := range all {
		row, known := recoveryNonceEntry(key, value)
		if !known || row.name != name || protected[row.scope] {
			continue
		}
		if _, used := all[nonceScopePrefix+row.scope]; used {
			continue
		}
		remove[key] = true
		scopes[row.scope] = name
	}
	return remove, scopes
}
