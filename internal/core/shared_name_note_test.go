// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import (
	"strings"
	"testing"
)

// sharedNameNote is the addressing half of register's name_taken: it names
// every open holder of the name and says what a peer's send to it now does.
// Each branch is a different claim about where mail goes, so each is pinned.
func TestSharedNameNoteSaysWhereASendToTheNameGoes(t *testing.T) {
	s := NewState("t", DefaultLimits())
	s.Agents["cat-old"] = &Agent{ID: "cat-old", Name: "catalogue", Status: StatusDormant}
	s.Agents["cat-gone"] = &Agent{ID: "cat-gone", Name: "catalogue", Status: StatusClosed}

	// The new row's id IS the name: an id wins, so it now captures that mail.
	got := s.sharedNameNote("catalogue", "catalogue")
	if !strings.Contains(got, "cat-old (dormant)") || !strings.Contains(got, "now reaches you, not them") ||
		strings.Contains(got, "cat-gone") {
		t.Errorf("id-equals-name note = %q, want the open holder named and the capture stated", got)
	}

	// The new row was suffixed: the name is shared and does not address it.
	got = s.sharedNameNote("catalogue-2", "catalogue")
	if !strings.Contains(got, "only one Dibs can wake, or is refused") || !strings.Contains(got, "catalogue-2") {
		t.Errorf("suffixed note = %q, want the reachability rule and the id to publish", got)
	}

	// The name is another row's ID: that row wins every send, and
	// shadowedNameNote says so. A reachability sentence would be false.
	s.Agents["dog"] = &Agent{ID: "dog", Name: "dog", Status: StatusActive}
	if got := s.sharedNameNote("dog-2", "dog"); got != "" {
		t.Errorf("name that is another row's id: got %q, want nothing", got)
	}

	// Nobody else open holds it, or there is no name: nothing to say.
	if got := s.sharedNameNote("solo", "solo"); got != "" {
		t.Errorf("unshared name: got %q", got)
	}
	if got := s.sharedNameNote("x", ""); got != "" {
		t.Errorf("empty name: got %q", got)
	}
}
