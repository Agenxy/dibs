// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/agenxy/dibs/internal/localtransport"
	"github.com/agenxy/dibs/internal/procinfo"
)

const (
	scopedNamePrefix       = "session:v1:"
	scopedNonceOwnerPrefix = "owner:v1:"
	nonceScopePrefix       = "scope:v1:"
	nonceScopeFirstSweep   = "scope:v1:first-sweep"
	nonceScopeLastSweep    = "scope:v1:last-sweep"
	nonceScopeSweepEvery   = 6 * time.Hour
	nonceScopeRetention    = 90 * 24 * time.Hour
	nonceTempGrace         = 48 * time.Hour
)

// Older writers decode a string map and copy unfamiliar keys on each write.
// Keep the metadata in that format, with keys outside the directory namespaces.
type nonceScopeUse struct {
	Kind     string `json:"kind"`
	LastUsed int64  `json:"last_used"`
	PID      int    `json:"pid,omitempty"`
	Start    string `json:"start,omitempty"`
}

func noteNonceScopeUse(all map[string]string, name, scope string, now time.Time) bool {
	key := nonceScopePrefix + name
	var previous nonceScopeUse
	if json.Unmarshal([]byte(all[key]), &previous) == nil {
		age := now.Sub(time.Unix(previous.LastUsed, 0))
		if age >= 0 && age < nonceScopeSweepEvery {
			return false
		}
	}
	kind, binding, _ := strings.Cut(scope, ":")
	use := nonceScopeUse{Kind: kind, LastUsed: now.Unix()}
	if kind == "bridge-process" {
		pid, started, _ := strings.Cut(binding, ":")
		use.PID, _ = strconv.Atoi(pid)
		use.Start = started
	}
	raw, _ := json.Marshal(use)
	all[key] = string(raw)
	return true
}

type nonceInventory struct {
	uses map[string]nonceScopeUse
	live map[int]string
}

func nonceSweepDue(all map[string]string, now time.Time) bool {
	last, _ := strconv.ParseInt(all[nonceScopeLastSweep], 10, 64)
	age := now.Sub(time.Unix(last, 0))
	return last == 0 || age < 0 || age >= nonceScopeSweepEvery
}

// An explicit choice already answers the exact scope's lookup. Keep its
// saved digest as well: older writers that change the choice preserve that
// row as a historical credential. Only the identical canonical copy can go.
func compactNonceChoices(all map[string]string) {
	for key, choice := range all {
		canonical, ok := strings.CutSuffix(key, "\x00choice")
		if !ok || choice == "" || all[canonical] != choice {
			continue
		}
		dir, name, _ := strings.Cut(canonical, "\x00")
		if !strings.HasPrefix(dir, "dir:v1:") || !strings.HasPrefix(name, scopedNamePrefix) {
			continue
		}
		if all[canonical+"\x00"+fmtNonceDigest(choice)] == choice {
			delete(all, canonical)
		}
	}
}

var nonceTempSweeps sync.Map

func recoverNonceWrites(dir string) error {
	for _, name := range []string{scopedNoncePending, legacyNoncePending} {
		path := filepath.Join(dir, name)
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if info.IsDir() {
			return fmt.Errorf("interrupted nonce cache pathname %s is a directory; move it aside", name)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		slog.Debug("removed an interrupted nonce cache entry", "name", name)
	}
	now := time.Now()
	if last, ok := nonceTempSweeps.Load(dir); !ok || now.Sub(last.(time.Time)) >= nonceScopeSweepEvery {
		removeAbandonedNonceWrites(dir, now)
		nonceTempSweeps.Store(dir, now)
	}
	return nil
}

// The caller holds the kernel lock for current writers. Legacy writers may
// still use their own lock. Leave their temporaries alone while it exists and
// allow for interrupted writers by removing only regular, aged CreateTemp
// files. The two authoritative JSON files have distinct names.
func removeAbandonedNonceWrites(dir string, now time.Time) {
	if _, err := os.Lstat(filepath.Join(dir, nonceStore+".lock")); !os.IsNotExist(err) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Debug("could not inspect the nonce cache directory for interrupted writes", "err", err)
		return
	}
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), ".nonces-")
		if !ok {
			continue
		}
		if _, err := strconv.ParseUint(suffix, 10, 64); err != nil {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || now.Sub(info.ModTime()) < nonceTempGrace {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if localtransport.PrivateFile(path, false) != nil {
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			slog.Debug("could not remove an interrupted nonce cache write", "err", err)
		}
	}
}

func maintainNonceScopes(all map[string]string, current string, now time.Time, inventory nonceInventory) bool {
	if !nonceSweepDue(all, now) {
		return false
	}
	first, _ := strconv.ParseInt(all[nonceScopeFirstSweep], 10, 64)
	if first == 0 || first > now.Unix() {
		first = now.Unix()
		all[nonceScopeFirstSweep] = strconv.FormatInt(first, 10)
	}
	all[nonceScopeLastSweep] = strconv.FormatInt(now.Unix(), 10)
	cutoff := now.Add(-nonceScopeRetention).Unix()
	uses, protected := scopedNonceRetentionInputs(all, current)
	pruneNonceEntries(all, uses, protected, expiredNonceScopes(uses, cutoff, inventory), first <= cutoff)
	return true
}

func scopedNonceRetentionInputs(all map[string]string, current string) (map[string]nonceScopeUse, map[string]bool) {
	uses := map[string]nonceScopeUse{}
	protected := map[string]bool{current: true}
	for key, value := range all {
		if strings.HasPrefix(key, scopedNonceOwnerPrefix) {
			protected[value] = true
		}
		if name, ok := strings.CutPrefix(key, nonceScopePrefix); ok && strings.HasPrefix(name, scopedNamePrefix) {
			var use nonceScopeUse
			if json.Unmarshal([]byte(value), &use) == nil && use.LastUsed > 0 {
				uses[name] = use
			}
		}
	}
	return uses, protected
}

func expiredNonceScopes(uses map[string]nonceScopeUse, cutoff int64, inventory nonceInventory) map[string]bool {
	expired := map[string]bool{}
	for name, use := range uses {
		if use.Kind != "bridge-process" {
			expired[name] = use.LastUsed <= cutoff
			continue
		}
		if use.PID <= 1 || use.Start == "" {
			continue // malformed process evidence is UNKNOWN, not a departed owner
		}
		if before, observed := inventory.uses[name]; !observed || before != use {
			continue // do not prune a scope added or changed after the inventory began
		}
		expired[name] = nonceProcessExpired(inventory.live, use)
	}
	return expired
}

func nonceProcessExpired(live map[int]string, use nonceScopeUse) bool {
	if len(live) == 0 {
		return false // UNKNOWN keeps credentials, regardless of their observation age
	}
	return live[use.PID] != use.Start
}

func nonceScopeProcesses() map[int]string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	rows, err := procinfo.Snapshot(ctx)
	if err != nil {
		return nil
	}
	live := make(map[int]string, len(rows))
	for _, row := range rows {
		if stamp := procinfo.Stamp(row.Start); stamp != "" {
			live[row.PID] = stamp
		}
	}
	return live
}

func pruneNonceEntries(
	all map[string]string, uses map[string]nonceScopeUse, protected, expired map[string]bool, opaqueExpired bool,
) {
	for key, value := range all {
		if name, ok := strings.CutPrefix(key, nonceScopePrefix); ok {
			if expired[name] && !protected[name] {
				delete(all, key)
			}
			continue
		}
		if strings.HasPrefix(key, scopedNonceOwnerPrefix) {
			continue
		}
		dir, suffix, _ := strings.Cut(key, "\x00")
		name, _, extra := strings.Cut(suffix, "\x00")
		if !strings.HasPrefix(name, scopedNamePrefix) {
			continue
		}
		_, tracked := uses[name]
		redundant := !extra && !strings.HasPrefix(dir, "dir:v1:") && all["dir:v1:"+key] == value
		if !protected[name] && (redundant || expired[name] || !tracked && opaqueExpired) {
			delete(all, key)
		}
	}
}
