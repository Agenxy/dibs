// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"fmt"
	"time"
)

const (
	releaseVisibilityBudget   = 10 * time.Second
	releaseVisibilityInterval = 500 * time.Millisecond
)

// Only use after a successful mutation. inspect returns a pending description
// for a stale observation, or an error for a state that must refuse immediately.
func waitForRelease(ctx context.Context, c config, run runner,
	inspect func(releaseStatus) (pending string, err error),
) (releaseStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, releaseVisibilityBudget)
	defer cancel()
	last := "no completed listing"
	for ctx.Err() == nil {
		s, exists, err := listedStatus(ctx, c, run)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			return releaseStatus{}, err
		}
		last = "tag absent"
		if exists {
			if s.ID == 0 {
				return releaseStatus{}, fmt.Errorf("release %s has no positive ID", s.Tag)
			}
			pending, err := inspect(s)
			if err != nil || pending == "" {
				return s, err
			}
			last = fmt.Sprintf("release %d draft=%t immutable=%t assets=%d: %s",
				s.ID, s.Draft, s.Immutable, len(s.Assets), pending)
		}
		select {
		case <-ctx.Done():
		case <-time.After(releaseVisibilityInterval):
		}
	}
	return releaseStatus{}, fmt.Errorf("waiting for release %s visibility, last listing: %s: %w",
		targetOf(c).tag, last, ctx.Err())
}
