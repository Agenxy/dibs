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
	if err != nil || !info.Mode().IsRegular() || info.Size() <= scopedNonceWriteBudget*3/4 {
		return
	}
	const mib = 1 << 20
	what := fmt.Sprintf("the recovery cache uses %.1f MiB of its %d MiB write limit",
		float64(info.Size())/mib, scopedNonceWriteBudget/mib)
	fix := "If a write would exceed the limit, Dibs refuses new automatic registrations that need to save " +
		"a recovery credential. Keep the cache so existing agents can recover their mail."
	f, err := os.Open(path) // #nosec G304 -- fixed private recovery-cache filename
	if err == nil {
		defer func() { _ = f.Close() }()
		if date := untrackedNonceExpiry(io.LimitReader(f, scopedNonceWriteBudget), time.Now()); !date.IsZero() {
			fix += " A successful cleanup can expire untracked entries from " + date.UTC().Format("2 Jan 2006") + " UTC onward."
		}
	}
	d.warn(what, fix)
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
