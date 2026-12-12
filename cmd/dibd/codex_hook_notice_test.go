// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package main

import (
	"context"
	"errors"
	"testing"
)

func TestCodexApprovalNoticeDeduplicatesAcrossRestartAndResetsAfterClear(t *testing.T) {
	dir := t.TempDir()
	bad := clientDriftState{"modified-state", "Dibs hooks are modified"}
	var calls []string
	post := func(_ context.Context, _, episode, _ string) error {
		calls = append(calls, episode)
		return nil
	}
	for range 2 {
		if err := bad.notify(t.Context(), dir, "codex-hook-approval", post); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 1 || calls[0] == "" {
		t.Fatalf("unchanged failure generated repeated notices: %v", calls)
	}
	for _, state := range []clientDriftState{{}, bad, {key: "clear"}, bad} {
		if err := state.notify(t.Context(), dir, "codex-hook-approval", post); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 2 || calls[0] == calls[1] {
		t.Fatalf("observed recovery did not permit a later recurrence: %v", calls)
	}
}

func TestCodexApprovalNoticeRetriesAWriterFailureWithTheSameEpisode(t *testing.T) {
	dir := t.TempDir()
	bad := clientDriftState{"modified-state", "Dibs hooks are modified"}
	var calls []string
	failure := errors.New("fixture writer reply was lost")
	post := func(_ context.Context, _, episode, _ string) error {
		calls = append(calls, episode)
		if len(calls) == 1 {
			return failure
		}
		return nil
	}
	if err := bad.notify(t.Context(), dir, "codex-hook-approval", post); !errors.Is(err, failure) {
		t.Fatalf("writer failure became a successful delivery: %v", err)
	}
	if err := bad.notify(t.Context(), dir, "codex-hook-approval", post); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0] == "" || calls[0] != calls[1] {
		t.Fatalf("the pending notice lost its deduplication identity: %v", calls)
	}
}
