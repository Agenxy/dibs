// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

func (d *diagnosis) checkRecoveryCache() {
	path := nonceStorePath(scopedNamePrefix)
	if path == "" {
		return
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= recoveryCacheWarnAt {
		return
	}
	const mib = 1 << 20
	what := fmt.Sprintf("the recovery cache uses %.1f MiB of its %d MiB write limit",
		float64(info.Size())/mib, scopedNonceWriteBudget/mib)
	fix := "If a write would exceed the limit, Dibs refuses new automatic registrations that need to save " +
		"a recovery credential. Keep the cache so existing agents can recover their mail."
	fix += " Run dibs recovery-cache to inspect counts; an administrator can explicitly retire one closed name's " +
		"untracked scopes with dibs recovery-cache --retire NAME. " +
		"This changes implicit recovery and creates a private undo copy."
	f, err := os.Open(path) // #nosec G304 -- fixed private recovery-cache filename
	if err == nil {
		defer func() { _ = f.Close() }()
		if date := untrackedNonceExpiry(io.LimitReader(f, scopedNonceWriteBudget), time.Now()); !date.IsZero() {
			fix += " A successful cleanup can expire untracked entries from " +
				date.UTC().Format("2 Jan 2006") + " UTC onward."
		}
		if _, err := f.Seek(0, io.SeekStart); err == nil {
			counts, err := scanRecoveryNameCounts(io.LimitReader(f, scopedNonceWriteBudget))
			if err == nil && info.Size() <= scopedNonceWriteBudget {
				fix += largestUntrackedRecoveryName(counts)
			}
		}
	}
	d.warn(what, fix)
}

func largestUntrackedRecoveryName(counts []recoveryNameCount) string {
	var largest recoveryNameCount
	for _, group := range counts {
		if group.UntrackedScopes > largest.UntrackedScopes {
			largest = group
		}
	}
	if largest.UntrackedScopes == 0 {
		return " No recognized scopes without a use record were found."
	}
	return fmt.Sprintf(" Most untracked scopes: %q (%d scopes without a use record).",
		largest.Name, largest.UntrackedScopes)
}

// Stream the sweep marker from the string map without loading every private
// credential into the diagnosis. An absent or malformed marker gives no date.
func untrackedNonceExpiry(r io.Reader, now time.Time) time.Time {
	decoder := json.NewDecoder(r)
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return time.Time{}
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			break
		}
		var value string
		if err := decoder.Decode(&value); err != nil {
			break
		}
		if key != nonceScopeFirstSweep {
			continue
		}
		unix, err := strconv.ParseInt(value, 10, 64)
		first := time.Unix(unix, 0)
		if err == nil && unix > 0 && !first.After(now) {
			return first.Add(nonceScopeRetention)
		}
		break
	}
	return time.Time{}
}
