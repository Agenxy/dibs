// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package ledger

import (
	"reflect"
	"slices"
	"testing"

	"github.com/agenxy/dibs/internal/core"
)

func TestRetentionInputWireFieldsAreFrozen(t *testing.T) {
	all := map[string]bool{}
	for typ, want := range map[reflect.Type][]string{
		reflect.TypeFor[core.RetentionInputs](): {"mailbox_cap", "post_cap", "sweep"},
		reflect.TypeFor[core.SweepRetention](): {
			"announcements", "archive_ns", "blob_grace_ns", "blob_store_bytes", "blob_ttl_ns",
			"claim_lease_ns", "claim_max_life_ns", "consumed_ns", "dedup_per_agent", "dedup_window_ns",
			"dormancy_max_ns", "stale_grace_ns", "terminal",
		},
	} {
		got := declaredTagsOf(typ)
		for _, tag := range got {
			all[tag] = true
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s recorded inputs changed: got %v want %v", typ, got, want)
		}
	}
	if got := fingerprint(all); got != "sha256:42d7be985b402f43" {
		t.Fatalf("recorded retention vocabulary changed: %s", got)
	}
}
