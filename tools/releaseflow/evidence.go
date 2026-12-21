// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const (
	evidenceVisibilityBudget   = 10 * time.Second
	evidenceVisibilityInterval = 500 * time.Millisecond
)

// Evidence is produced AFTER the immutable payload and real read-only retry,
// so it needs a SECOND release. No unverifiable pre-publication outcome flags.
// Existing evidence (even an empty draft) is a collision, never a retry target.
func publishEvidence(ctx context.Context, c config, run runner) error {
	if err := rehearsalContext(c); err != nil {
		return err
	}
	c.publicationRun = c.runID
	d := targetOf(c)
	tag := evidenceTag(c, c.attempt)
	lookup := c
	lookup.destination.tag = tag
	if _, exists, err := listedStatus(ctx, lookup, run); err != nil {
		return err
	} else if exists {
		return errors.New("evidence release already exists; retry collided, NEVER overwrite or reuse")
	}
	dir := os.Getenv("RUNNER_TEMP")
	blob, bundle := filepath.Join(dir, publicationFile), filepath.Join(dir, publicationBundle)
	if _, err := readPublication(blob); err != nil {
		return err
	}
	if _, err := run(ctx, nil, "cosign", "sign-blob", "--yes", "--bundle", bundle, blob); err != nil {
		return err
	}
	if err := verifyScratchSignature(ctx, c, blob, bundle, run); err != nil {
		return err
	}
	// Fixed scratch API, not origin: a rewritten Git remote cannot turn this
	// evidence tag writer into a production tag writer. Existing refs refuse.
	if _, err := run(ctx, nil, "gh", "api", "repos/"+d.repository+"/git/refs",
		"-f", "ref=refs/tags/"+tag, "-f", "sha="+c.sha); err != nil {
		return err
	}
	notes := rehearsalWarning + ". Signed proof only; payload identity: " + d.identity()
	if _, err := run(ctx, nil, "gh", "release", "create", tag, "--repo", d.repository, "--verify-tag", "--draft",
		"--title", rehearsalWarning+" (evidence)", "--notes", notes); err != nil {
		return err
	}
	if _, err := run(ctx, nil, "gh", "release", "upload", tag, "--repo", d.repository, blob, bundle); err != nil {
		return err
	}
	if err := checkEvidence(ctx, c, lookup, dir, false, run); err != nil {
		return err
	}
	if _, err := run(ctx, nil, "gh", "release", "edit", tag, "--repo", d.repository, "--draft=false"); err != nil {
		return err
	}
	return checkEvidence(ctx, c, lookup, dir, true, run)
}

func checkEvidence(ctx context.Context, c, lookup config, stage string, public bool, run runner) error {
	if err := waitForEvidence(ctx, lookup, public, run); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "dibs-evidence-readback-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	d := targetOf(lookup)
	if _, err = run(ctx, nil, "gh", "release", "download", d.tag, "--repo", d.repository,
		"--dir", dir, "--pattern", publicationFile, "--pattern", publicationBundle); err != nil {
		return err
	}
	if err = verifyScratchSignature(ctx, c,
		filepath.Join(dir, publicationFile), filepath.Join(dir, publicationBundle), run); err != nil {
		return err
	}
	for _, name := range []string{publicationFile, publicationBundle} {
		want, err := digest(filepath.Join(stage, name))
		if err != nil {
			return err
		}
		got, err := digest(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("evidence asset %s differs from signed stage", name)
		}
	}
	return nil
}

// Only called after a successful evidence write. The pre-create collision
// check, signature verification and byte readback remain single-shot.
func waitForEvidence(ctx context.Context, lookup config, public bool, run runner) error {
	ctx, cancel := context.WithTimeout(ctx, evidenceVisibilityBudget)
	defer cancel()
	var pending error
	for ctx.Err() == nil {
		s, exists, err := listedStatus(ctx, lookup, run)
		if err != nil {
			return errors.Join(pending, err)
		}
		var stale bool
		stale, pending = evidenceVisibility(s, exists, public)
		if !stale {
			return pending
		}
		select {
		case <-ctx.Done():
		case <-time.After(evidenceVisibilityInterval):
		}
	}
	return errors.Join(pending, fmt.Errorf("waiting for evidence release listing: %w", ctx.Err()))
}

func evidenceVisibility(s releaseStatus, exists, public bool) (stale bool, err error) {
	if !exists {
		return true, errors.New("evidence release is missing from the listing")
	}
	if s.ID == 0 || (!public && !s.Draft) {
		return false, errors.New("evidence release has no ID or became public before draft verification")
	}
	seen := make(map[string]bool)
	for _, a := range s.Assets {
		if seen[a.Name] {
			return false, errors.New("evidence release has duplicate assets")
		}
		if a.Name != publicationFile && a.Name != publicationBundle {
			return false, errors.New("evidence release must have exact receipt and bundle")
		}
		seen[a.Name] = true
	}
	if len(seen) < 2 {
		return true, errors.New("evidence release is missing the receipt or bundle")
	}
	if public && s.Draft {
		return true, errors.New("evidence release is still listed as a draft")
	}
	if public && !s.Immutable {
		return true, errors.New("evidence release is not immutable")
	}
	return false, nil
}
