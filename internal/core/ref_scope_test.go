// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package core

import "testing"

// A space carries a ref only when the ref names it. Each branch is a way a
// space legitimately names one; the last two are the 722131 failure, a ref
// that merely sits in some member's slot.
func TestASpaceCarriesOnlyTheRefsThatNameIt(t *testing.T) {
	cases := []struct {
		ch   Space
		ref  string
		want bool
	}{
		{Space{ID: "pr-794"}, "pr:794", true},
		{Space{ID: "pr-794-2"}, "pr:794", true},
		{Space{ID: "pr-7940"}, "pr:794", false},
		{Space{ID: "pr-794-x"}, "pr:794", false},
		{Space{ID: "s", Key: "key:abc"}, "key:abc", true},
		{Space{ID: "s", Topic: "Fixing PR:794 routing"}, "pr:794", true},
		{Space{ID: "pr-282", Topic: "coordination guidance"}, "pr:794", false},
		{Space{ID: "dibs-work-3c000b", Topic: "remote invite design"}, "pr:794", false},
	}
	for _, c := range cases {
		ch := c.ch
		if got := carriesRef(&ch, c.ref); got != c.want {
			t.Errorf("carriesRef(%+v, %q) = %v, want %v", c.ch, c.ref, got, c.want)
		}
	}
	if carriesRef(nil, "pr:1") || carriesRef(&Space{ID: "x"}, "") {
		t.Error("nil space or empty ref must carry nothing")
	}
}

// An author parked on review and its reviewer are a handoff, in either order;
// two checkers, or a checker with nobody waiting, are not.
func TestAReviewerAndAWaitingAuthorAreAHandoff(t *testing.T) {
	if !ReviewerAndAuthor("review", "", "", "reviewer") || !ReviewerAndAuthor("", "x", "audit", "") {
		t.Error("reviewer and waiting author not recognised")
	}
	if ReviewerAndAuthor("review", "", "test", "someone") {
		t.Error("two checkers are not an author and a reviewer")
	}
	if ReviewerAndAuthor("review", "", "implement", "") {
		t.Error("nobody is waiting: Complementary covers that pair, not this rule")
	}
}
