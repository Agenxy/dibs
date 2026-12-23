// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package engine

import (
	"maps"
	"slices"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

// Undo exactly the measured null-to-[] public delta to compare against the
// original reply hashes. This never rewrites State, the ring, nullable pointers,
// any Op/event result convention, nonempty arrays, or any other public field.
// Validate the UNNORMALISED actual output before making the historical copy.
func beforeCanonicalBoardArrays(t *testing.T, result core.Result, state *core.State) core.Result {
	t.Helper()
	board, present := result["board"].(map[string]any)
	if !present {
		return result
	}
	copyResult, copyBoard := maps.Clone(result), maps.Clone(board)
	rows := board["agents"].([]map[string]any)
	copyRows := make([]map[string]any, 0, len(rows))
	changed := false
	for _, row := range rows {
		a := state.Agents[row["id"].(string)]
		if a == nil {
			t.Fatal("setup: canary board row has no State owner")
		}
		sessions := row["sessions"].(map[string]any)
		copyRow, copySessions := maps.Clone(row), maps.Clone(sessions)
		for key, recorded := range map[string][]string{"aliases": a.SessionAliases, "guessed": a.GuessedSessions} {
			actual, ok := sessions[key].([]string)
			if !ok || actual == nil || !slices.Equal(actual, recorded) {
				t.Fatalf("unnormalised public sessions.%s must be an owned array of the recorded values: %v", key, sessions[key])
			}
			changed = changed || recorded == nil
			copySessions[key] = slices.Clone(recorded)
		}
		copyRow["sessions"] = copySessions
		copyRows = append(copyRows, copyRow)
	}
	copyBoard["agents"], copyResult["board"] = copyRows, copyBoard
	if changed && boardReplyHash(t, copyResult) == boardReplyHash(t, result) {
		t.Fatal("unnormalised public reply did not contain the independently checked null-to-array delta")
	}
	return copyResult
}
