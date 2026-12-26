// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

package boardbackup

import (
	"testing"

	"github.com/agenxy/dibs/internal/core"
	"github.com/agenxy/dibs/internal/incidentfloor"
)

func TestSuccessorRenewalRespectsRecordedArchiveCut(t *testing.T) {
	b := custodyBoard{Archives: []incidentfloor.Archive{
		{Generation: 1, Serial: 50, Head: "older-generation"},
		{Generation: 2, Serial: 10, Head: "current-generation"},
	}}
	for _, tc := range []struct {
		name   string
		serial uint64
		head   string
		refuse bool
	}{
		{"below-current-archive", 9, "earlier", true},
		{"fork-at-current-archive", 10, "different", true},
		{"same-cut", 10, "current-generation", false},
		{"above-current-archive", 11, "later", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := incidentfloor.ReadyReceipt{
				Floor: core.IncidentFloor{Number: 2}, Cut: incidentfloor.Cut{Serial: tc.serial, Head: tc.head},
			}
			if err := b.checkRenewalArchives(r); (err != nil) != tc.refuse {
				t.Fatalf("wrong decision at recorded archive: %v", err)
			}
		})
	}
}
